package executor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/proxy"
)

// The native Lebrel picture lane.
//
// It mirrors the chat lane (lebrelNativeRun) over the same account pool, but
// against the free picture endpoint and the picture allowance. The two lanes
// share the credentials and the counter persistence; they do NOT share the
// rotation or the locks, because the upstream meters the two allowances
// separately: an account out of chat turns can still make pictures, and the
// reverse. A picture failure parks the account for the picture lane only.

// LebrelImageResult is one generated picture.
type LebrelImageResult struct {
	// B64 is the base64 image payload.
	B64 string
	// Mime is the image media type.
	Mime string
	// Width and Height are the picture's pixel dimensions.
	Width  int
	Height int
	// Seed is the seed the upstream used.
	Seed int
	// Account identifies the account that served the picture.
	Account string
}

// lebrelNativeBaseURL is the origin the native lanes dial. It is a package
// variable so the tests can point them at a fake upstream; production leaves it
// at the real origin.
var lebrelNativeBaseURL = lebrel.BaseURL

// SetLebrelNativeBaseURLForTest points the native lanes at another origin.
//
// It is the seam the fake upstream needs: the picture lane has no other way
// to be exercised without dialling lebrel.ai.
func SetLebrelNativeBaseURLForTest(origin string) {
	lebrelNativeBaseURL = strings.TrimRight(strings.TrimSpace(origin), "/")
	if lebrelNativeBaseURL == "" {
		lebrelNativeBaseURL = lebrel.BaseURL
	}
}

// lebrelNewUpstreamClient builds the client the native lanes use, honouring the
// test seam and the request's transport.
//
// The chat lane and the picture lane share it on purpose: the seam is what
// makes the lane testable at all, and a seam that only one of the two lanes
// honours means the other one can only be exercised against the real
// upstream — or, as the fallback suite had to do, with an exhausted account
// as a stand-in for "the upstream refuses", which is a different thing.
func lebrelNewUpstreamClient(client *http.Client) *lebrel.Client {
	return lebrel.NewClient(lebrel.WithHTTPClient(client), lebrel.WithBaseURL(lebrelNativeBaseURL))
}

// GenerateLebrelImage runs one picture on the connection's pool.
//
// The rotation is the picture lane's: take the accounts with pictures left,
// try them in the picture lane's round-robin order, and stop at the first that
// answers. A refusal is about the request, so it stops the loop; an exhausted
// account is parked for this lane only and the next candidate is tried.
func GenerateLebrelImage(req *Request, prompt, size string, seed int) (*LebrelImageResult, error) {
	if req == nil {
		return nil, fmt.Errorf("lebrel: no request")
	}
	accounts, err := LebrelAccountsFromConnData(req.ConnData)
	if err != nil {
		return nil, fmt.Errorf("lebrel: read the connection's account pool: %w", err)
	}
	if len(accounts) == 0 {
		return nil, &proxy.UpstreamError{
			StatusCode: http.StatusServiceUnavailable,
			Body:       []byte(`{"error":{"code":"lebrel_no_accounts","message":"the lebrel connection carries no session account"}}`),
		}
	}
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	pool := lebrelPoolFor(req.ConnectionID, accounts)
	candidates := pool.ImageCandidates(now)
	if len(candidates) == 0 {
		return nil, &lebrel.PictureError{
			Code:    "pictures_day_used",
			Message: "every lebrel account is out of pictures until the daily reset",
		}
	}
	upstream := lebrelNewUpstreamClient(req.Client)
	lastErr := error(nil)
	sawExhaustion := false
	for _, account := range candidates {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		result, err := upstream.GenerateImage(ctx, account.Cookies, prompt, size, seed)
		if err == nil {
			pool.NoteImage(account.Email, now)
			lebrelPersistCounters(req, pool)
			return lebrelImageResult(result, account.Email), nil
		}
		// A refusal is a property of the REQUEST: the next account would
		// return the same answer, so the loop stops instead of burning
		// another account's allowance on it.
		if errors.Is(err, lebrel.ErrImageRefused) {
			return nil, err
		}
		lastErr = err
		// A stale session is the account's problem and it is fixable: sign
		// in again and retry the picture once.
		if errors.Is(err, lebrel.ErrSessionExpired) && account.Password != "" {
			fresh, signInErr := lebrel.SignIn(ctx, req.Client, account.Email, account.Password)
			if signInErr != nil {
				pool.LockImage(account.Email, "re-login failed: "+signInErr.Error(), now.Add(5*time.Minute))
				continue
			}
			// The fresh cookie is stamped with the moment it was
			// issued, exactly as the chat lane stamps it: the marker
			// is what tells a later sync that this cookie is newer
			// than the one the Collector holds.
			pool.UpdateSession(account.Email, fresh, now)
			result, retryErr := upstream.GenerateImage(ctx, fresh, prompt, size, seed)
			if retryErr == nil {
				pool.NoteImage(account.Email, now)
				lebrelPersistCounters(req, pool)
				return lebrelImageResult(result, account.Email), nil
			}
			err = retryErr
			if errors.Is(err, lebrel.ErrImageRefused) {
				return nil, err
			}
			lastErr = err
		}
		// Picture exhaustion parks the account for THIS lane until the
		// reset the upstream named (or the next UTC midnight). The chat
		// lane is untouched: the allowances are separate.
		if errors.Is(err, lebrel.ErrImagesExhausted) {
			sawExhaustion = true
			pool.LockImage(account.Email, err.Error(), lebrelImageReset(now, err))
			continue
		}
		// A transient failure parks the account briefly; a session that
		// could not be renewed parks it for longer.
		lock := 60 * time.Second
		if errors.Is(err, lebrel.ErrSessionExpired) {
			lock = 600 * time.Second
		}
		pool.LockImage(account.Email, err.Error(), now.Add(lock))
	}
	if lastErr == nil {
		lastErr = &lebrel.PictureError{Code: "picture_failed", Message: "no account served the picture"}
	}
	// When every candidate failed for a reason the accounts did not cause,
	// the per-account picture locks are wrong. Exhaustion is deliberately
	// NOT unlocked: it is a real per-account condition that keeps until the
	// reset.
	if !sawExhaustion && len(candidates) >= len(accounts) && len(accounts) > 1 {
		pool.UnlockAllImages()
	}
	return nil, lastErr
}

// lebrelImageResult converts the client's result to the executor's.
func lebrelImageResult(result *lebrel.ImageResult, account string) *LebrelImageResult {
	return &LebrelImageResult{
		B64:     result.B64,
		Mime:    result.Mime,
		Width:   result.Width,
		Height:  result.Height,
		Seed:    result.Seed,
		Account: account,
	}
}

// lebrelImageReset returns when a picture exhaustion clears.
//
// The upstream names the reset instant in its wall banner; when it does not,
// the allowance resets at 00:00 UTC, exactly like the chat turns.
func lebrelImageReset(now time.Time, err error) time.Time {
	var picErr *lebrel.PictureError
	if errors.As(err, &picErr) && !picErr.RetryAt.IsZero() {
		return picErr.RetryAt
	}
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
}

// LebrelImageUpstreamError maps a picture-lane failure onto the status and
// body the client should see.
//
// The vocabulary mirrors the upstream's and the chat lane's:
//
//   - an exhausted picture allowance is a 502, because the reset is at 00:00
//     UTC and a minute would be a lie;
//   - a refusal is a 400, because the request is what the upstream refused;
//   - a locked (paid) result is a 402, because the free allowance does not
//     cover it;
//   - a session that expired and could not be renewed is a 401.
func LebrelImageUpstreamError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, lebrel.ErrImagesExhausted):
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadGateway,
			Body:       []byte(`{"error":{"code":"pictures_day_used","message":"all lebrel accounts are out of pictures; the free allowance resets at 00:00 UTC"}}`),
		}
	case errors.Is(err, lebrel.ErrImageRefused):
		return &proxy.UpstreamError{
			StatusCode: http.StatusBadRequest,
			Body:       []byte(`{"error":{"code":"picture_refused","message":"lebrel will not make this picture"}}`),
		}
	}
	var picErr *lebrel.PictureError
	if errors.As(err, &picErr) {
		status := http.StatusBadGateway
		switch picErr.Code {
		case "picture_refused":
			status = http.StatusBadRequest
		case "picture_locked":
			status = http.StatusPaymentRequired
		}
		body := fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, picErr.Code, lebrelTruncate(picErr.Message, 160))
		return &proxy.UpstreamError{StatusCode: status, Body: []byte(body)}
	}
	var upstream *lebrel.UpstreamError
	if errors.As(err, &upstream) {
		body := fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, upstream.Code, lebrelTruncate(upstream.Message, 160))
		return &proxy.UpstreamError{StatusCode: upstream.StatusCode, Body: []byte(body)}
	}
	return &proxy.UpstreamError{
		StatusCode: http.StatusBadGateway,
		Body:       []byte(fmt.Sprintf(`{"error":{"code":"lebrel_image_error","message":%q}}`, lebrelTruncate(err.Error(), 160))),
	}
}
