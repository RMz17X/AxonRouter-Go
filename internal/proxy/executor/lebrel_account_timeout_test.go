package executor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"axonrouter/proxy/internal/lebrel"
)

// The native Lebrel lane must not let one stalled account hold the whole
// turn.
//
// Measured on the production pool on 2026-12-11: two of four turns through
// the `lebrel-free` combo died at exactly the gateway's 90 s first-byte
// deadline while 130 healthy accounts sat unused. The rotation loop had no
// per-account bound, so an account that accepted the request and then went
// quiet consumed the entire request budget.
//
// These guards pin the bound itself.
type lebrelStallingTransport struct {
	// stallFor is how long the first account's request hangs.
	stallFor time.Duration
	// seen records the cookie of every attempt that reached the wire.
	seen []string
}

func (t *lebrelStallingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cookie := req.Header.Get("Cookie")
	t.seen = append(t.seen, cookie)
	if strings.Contains(cookie, "stall") {
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(t.stallFor):
			return nil, fmt.Errorf("stalled transport: %w", context.DeadlineExceeded)
		}
	}
	return nil, fmt.Errorf("upstream refused %s", cookie)
}

func lebrelTestClient(t *testing.T, transport http.RoundTripper) *http.Client {
	t.Helper()
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

func lebrelTestAccount(email, marker string) lebrel.Account {
	return lebrel.Account{
		Email:   email,
		Cookies: map[string]string{"__Secure-lebrel_identity.session_token": marker},
	}
}

// A stalled account is given the per-account bound and no more: the error
// says the ACCOUNT timed out, and the request's own context is still alive.
func TestLebrelAttemptIsBoundedByTheAccountTimeout(t *testing.T) {
	transport := &lebrelStallingTransport{stallFor: 5 * time.Second}
	upstream := lebrel.NewClient(lebrel.WithHTTPClient(lebrelTestClient(t, transport)))
	account := lebrelTestAccount("slow@example.com", "stall")

	// The request context is far longer than the per-account bound: the
	// point is that the ACCOUNT is bounded, not the request.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	start := time.Now()
	_, err := lebrelChatAttempt(ctx, upstream, account, account.Cookies,
		[]lebrel.Message{{Role: "user", Content: "hi"}}, "deepseek-v4.1-flash-uncensored", 16, 150*time.Millisecond)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("a stalled account produced no error")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("the attempt took %s, so the per-account bound did not apply", elapsed)
	}
	if !strings.Contains(err.Error(), "slow@example.com") {
		t.Errorf("error = %v, want it to name the account that timed out", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want it to wrap context.DeadlineExceeded", err)
	}
	if ctx.Err() != nil {
		t.Error("the request context was consumed by the account's own timeout")
	}
}

// The bound is configurable, and a typo falls back to the default instead of
// silently disabling it.
func TestLebrelAccountTimeoutHonoursTheEnvironment(t *testing.T) {
	t.Setenv(lebrelPerAccountTimeoutEnv, "")
	if got := lebrelAccountTimeout(); got != lebrelDefaultAccountTimeout {
		t.Fatalf("timeout = %s, want the default %s", got, lebrelDefaultAccountTimeout)
	}
	t.Setenv(lebrelPerAccountTimeoutEnv, "1200")
	if got := lebrelAccountTimeout(); got != 1200*time.Millisecond {
		t.Fatalf("timeout = %s, want 1.2s", got)
	}
	for _, bad := range []string{"abc", "0", "-5"} {
		t.Setenv(lebrelPerAccountTimeoutEnv, bad)
		if got := lebrelAccountTimeout(); got != lebrelDefaultAccountTimeout {
			t.Fatalf("timeout for %q = %s, want the default %s", bad, got, lebrelDefaultAccountTimeout)
		}
	}
}

// The rotation moves on to the next account when one stalls: the pool is
// bigger than the time one account is allowed to take.
func TestLebrelRotationMovesPastAStalledAccount(t *testing.T) {
	transport := &lebrelStallingTransport{stallFor: 5 * time.Second}
	upstream := lebrel.NewClient(lebrel.WithHTTPClient(lebrelTestClient(t, transport)))
	accounts := []lebrel.Account{
		lebrelTestAccount("slow@example.com", "stall"),
		lebrelTestAccount("next@example.com", "next"),
	}
	pool := lebrel.NewPool(accounts)
	candidates := pool.Candidates(time.Now())
	if len(candidates) < 2 {
		t.Fatalf("candidates = %d, want the whole pool", len(candidates))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var lastErr error
	for _, account := range candidates {
		_, err := lebrelChatAttempt(ctx, upstream, account, account.Cookies,
			[]lebrel.Message{{Role: "user", Content: "hi"}}, "deepseek-v4.1-flash-uncensored", 16, 150*time.Millisecond)
		if err == nil {
			t.Fatal("an account that never answers produced no error")
		}
		lastErr = err
		if strings.Contains(err.Error(), "slow@example.com") {
			continue
		}
		break
	}
	if lastErr == nil {
		t.Fatal("the rotation produced no error")
	}
	if strings.Contains(lastErr.Error(), "slow@example.com") {
		t.Fatalf("last error = %v, want the SECOND account's failure: the rotation did not move on", lastErr)
	}
	// The wire saw the stalled account AND the next one: the loop moved on
	// instead of stopping at the first account.
	sawStall, sawNext := false, false
	for _, cookie := range transport.seen {
		if strings.Contains(cookie, "stall") {
			sawStall = true
		}
		if strings.Contains(cookie, "next") {
			sawNext = true
		}
	}
	if !sawStall || !sawNext {
		t.Fatalf("the wire saw %v, want the stalled account AND the next one", transport.seen)
	}
}

// The environment variable must not leak into a build that cannot use it,
// and the default must stay inside the gateway's first-byte deadline so a
// stalled account can never eat the whole request budget.
func TestLebrelDefaultAccountTimeoutFitsTheFirstByteDeadline(t *testing.T) {
	if lebrelDefaultAccountTimeout >= 90*time.Second {
		t.Fatalf("the default per-account bound is %s, which is not below the 90s first-byte deadline",
			lebrelDefaultAccountTimeout)
	}
	if os.Getenv(lebrelPerAccountTimeoutEnv) != "" {
		t.Skip("the environment overrides the default")
	}
}
