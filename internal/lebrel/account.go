package lebrel

import (
	json "encoding/json/v2"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// TurnsPerDay is the free chat allowance: 20 chat turns per account per day,
// reset at 00:00 UTC.
const TurnsPerDay = 20

// ImagesPerDay is the free picture allowance: 20 pictures per account per day,
// reset at 00:00 UTC.
//
// It is a SEPARATE allowance from the chat turns. The upstream reports them as
// two independent counters on the account (`account.images.left` and
// `account.chat.free.left`), and spending one does not move the other: a pool
// account with no pictures left can still serve its full 20 chat turns, and
// the reverse. That is why the image lane has its own counter, its own day and
// its own rotation instead of reusing the chat ones.
const ImagesPerDay = 20

// Account is one lebrel.ai session account.
//
// The credentials live in the gateway's connection row, so they are stored
// the way every other provider stores a secret and never logged.
type Account struct {
	// Email identifies the account. It is the label the dashboard shows
	// and the identity the sign-in uses.
	Email string `json:"email"`
	// Password is the account's password. It is what lets the gateway
	// sign in again when the session cookie goes stale. It may be empty:
	// an account imported without one simply cannot be renewed.
	Password string `json:"password,omitempty"`
	// Cookies is the session cookie mapping. The upstream's session lives
	// in `__Secure-lebrel_identity.session_token`.
	Cookies map[string]string `json:"cookies,omitempty"`
	// APIKey is the inference key (`leb_live_…`). It is kept because the
	// dashboard shows it, but the free path does not use it: an inference
	// key only spends prepaid credit.
	APIKey string `json:"apiKey,omitempty"`
	// TurnsUsed is how many chat turns this account spent today.
	TurnsUsed int `json:"turnsUsed,omitempty"`
	// Day is the UTC day (YYYY-MM-DD) the turn counter belongs to. A
	// different day resets the counter.
	Day string `json:"day,omitempty"`
	// ImagesUsed is how many pictures this account generated today. It is
	// a different allowance from TurnsUsed: the upstream meters chat and
	// pictures separately, so one counter being spent says nothing about
	// the other.
	ImagesUsed int `json:"imagesUsed,omitempty"`
	// ImageDay is the UTC day (YYYY-MM-DD) the image counter belongs to.
	// It is tracked separately from Day so the two allowances roll
	// independently, but both reset on the same 00:00 UTC boundary.
	ImageDay string `json:"imageDay,omitempty"`
	// SessionUpdatedAt is when the session cookie was issued, as an
	// RFC 3339 moment in UTC.
	//
	// It is the freshness marker the merge rules compare on: the gateway
	// renews a stale cookie itself, and the Collector refreshes the same
	// accounts on its own schedule. Without the marker there is no way to
	// tell the fresh cookie from the stale one, and the merge would let
	// the stale one win.
	//
	// An empty marker means "this cookie was never timed" — an import or
	// a pre-marker row. It is the oldest of all, so a timed cookie always
	// beats it.
	SessionUpdatedAt string `json:"sessionUpdatedAt,omitempty"`
	// DeadAt is when the account was marked dead, as an RFC 3339 moment
	// in UTC.
	//
	// A dead account is one whose session the upstream refused and whose
	// renewal failed — the upstream asks for a human check the gateway
	// cannot pass. Retrying it burns turns on a cookie that cannot work,
	// so the account is taken out of the rotation until a sync brings a
	// cookie fresher than this mark.
	//
	// The mark is a moment and not a flag, because the revival rule needs
	// the same comparison the session merge uses: only a session fresher
	// than the death mark brings the account back.
	DeadAt string `json:"deadAt,omitempty"`
}

// SessionCookie returns the account's session cookie value, or an empty
// string when it has none.
func (a *Account) SessionCookie() string {
	if a == nil {
		return ""
	}
	return sessionCookieValue(a.Cookies)
}

// HasSession reports whether the account carries a session cookie.
//
// An account without one cannot spend the free allowance: the inference key
// alone answers `402 insufficient_quota`.
func (a *Account) HasSession() bool {
	return a.SessionCookie() != ""
}

// Remaining returns how many turns the account has left today.
func (a *Account) Remaining(now time.Time) int {
	a.RollDay(now)
	if a.TurnsUsed >= TurnsPerDay {
		return 0
	}
	return TurnsPerDay - a.TurnsUsed
}

// Exhausted reports whether the account has spent its daily allowance.
func (a *Account) Exhausted(now time.Time) bool {
	return a.Remaining(now) <= 0
}

// RollDay resets the counters when the UTC day changed.
//
// The allowance resets at 00:00 UTC, so the day boundary is the UTC day, not
// the local one. The chat and picture counters roll independently — each has
// its own day field — but on the same boundary, because the upstream resets
// both at midnight UTC.
func (a *Account) RollDay(now time.Time) {
	today := now.UTC().Format("2006-01-02")
	if a.Day != today {
		a.Day = today
		a.TurnsUsed = 0
	}
	if a.ImageDay != today {
		a.ImageDay = today
		a.ImagesUsed = 0
	}
}

// NoteTurn counts one spent chat turn against the account.
func (a *Account) NoteTurn(now time.Time) {
	a.RollDay(now)
	a.TurnsUsed++
}

// IsDead reports whether the account is marked dead.
//
// A dead account is out of the rotation until a sync brings a session
// fresher than the death mark. The mark is compared on the session's
// freshness marker, not on the wall clock: a cookie that was issued before
// the account died is exactly the cookie that could not work.
func (a *Account) IsDead() bool {
	if a == nil {
		return false
	}
	return strings.TrimSpace(a.DeadAt) != ""
}

// DeadSince returns the moment the account was marked dead.
func (a *Account) DeadSince() time.Time {
	if a == nil {
		return time.Time{}
	}
	return sessionMarkerTime(a.DeadAt)
}

// MarkDead stamps the death mark onto the account.
//
// The moment is the one the caller observed the failure at, so the mark
// says when the session died rather than when the write happened.
func (a *Account) MarkDead(at time.Time) {
	if a == nil {
		return
	}
	a.DeadAt = SessionMarker(at)
}

// Revive clears the death mark when a session fresher than it arrives.
//
// The rule is the mirror of the session merge: a session issued AFTER the
// account died is a session the account can work with, so the account comes
// back. A session that is not fresher leaves the account dead — the stale
// cookie that killed it cannot bring it back.
//
// It reports whether the account came back, so the caller can count the
// revival without re-reading the account.
func (a *Account) Revive(session Account) bool {
	if a == nil {
		return false
	}
	if !a.IsDead() {
		return false
	}
	dead := a.DeadSince()
	if dead.IsZero() {
		// A death mark without a readable moment cannot be compared, so
		// the account stays dead. Guessing "revived" would put the
		// account back into the rotation with the cookie that failed.
		return false
	}
	fresh := sessionMarkerTime(session.SessionUpdatedAt)
	if !fresh.After(dead) {
		return false
	}
	a.DeadAt = ""
	return true
}

// ImagesRemaining returns how many pictures the account has left today.
func (a *Account) ImagesRemaining(now time.Time) int {
	a.RollDay(now)
	if a.ImagesUsed >= ImagesPerDay {
		return 0
	}
	return ImagesPerDay - a.ImagesUsed
}

// ImagesExhausted reports whether the account has spent its daily picture
// allowance.
//
// It is a separate answer from Exhausted: the two allowances are metered
// separately upstream, so an account out of pictures can still serve chat.
func (a *Account) ImagesExhausted(now time.Time) bool {
	return a.ImagesRemaining(now) <= 0
}

// NoteImage counts one spent picture against the account.
func (a *Account) NoteImage(now time.Time) {
	a.RollDay(now)
	a.ImagesUsed++
}

// ErrNoSession is returned when an account carries no session cookie.
var ErrNoSession = errors.New("lebrel: the account has no session cookie")

// ParseAccountsJSONL reads the account pool out of a JSONL file.
//
// The format is the one the bridge's account file uses: one JSON object per
// line, each carrying an email, a password, the session cookies and the
// turn counters. A line that is not a JSON object, or that carries no
// email, is skipped — a file with one bad line must not cost the operator
// the other thirty-four accounts.
//
// The credentials are read, never printed: the function reports counts and
// the error a caller may log, and neither carries a cookie.
func ParseAccountsJSONL(data []byte) ([]Account, error) {
	var accounts []Account
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var raw struct {
			Email      string            `json:"email"`
			Password   string            `json:"password"`
			Cookies    map[string]string `json:"cookies"`
			APIKey     string            `json:"api_key"`
			TurnsUsed  int               `json:"turns_used"`
			Day        string            `json:"day"`
			ImagesUsed int               `json:"images_used"`
			ImageDay   string            `json:"image_day"`
			SessionAt  string            `json:"session_updated_at"`
			DeadAt     string            `json:"dead_at"`
		}
		if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
			// A malformed line is skipped rather than fatal: the pool is
			// the operator's asset and one bad line must not lose it.
			continue
		}
		email := strings.TrimSpace(raw.Email)
		if email == "" {
			continue
		}
		accounts = append(accounts, Account{
			Email:            email,
			Password:         raw.Password,
			Cookies:          raw.Cookies,
			APIKey:           raw.APIKey,
			TurnsUsed:        raw.TurnsUsed,
			Day:              raw.Day,
			ImagesUsed:       raw.ImagesUsed,
			ImageDay:         raw.ImageDay,
			SessionUpdatedAt: raw.SessionAt,
			DeadAt:           raw.DeadAt,
		})
	}
	return accounts, nil
}

// MarshalAccountsJSONL renders a pool back into the JSONL format.
//
// It is the mirror of ParseAccountsJSONL, so an operator can hand the
// gateway's own file to the bridge (or the other way round).
func MarshalAccountsJSONL(accounts []Account) ([]byte, error) {
	var out strings.Builder
	for _, account := range accounts {
		encoded, err := json.Marshal(map[string]any{
			"email":       account.Email,
			"password":    account.Password,
			"cookies":     account.Cookies,
			"api_key":     account.APIKey,
			"turns_used":  account.TurnsUsed,
			"day":         account.Day,
			"images_used": account.ImagesUsed,
			"image_day":   account.ImageDay,
			// The freshness marker and the death mark travel with the
			// account: a pool that is handed over and back must not
			// lose the moment its cookie was issued, nor the verdict
			// that keeps a dead account out of the rotation.
			"session_updated_at": account.SessionUpdatedAt,
			"dead_at":            account.DeadAt,
		})
		if err != nil {
			return nil, fmt.Errorf("lebrel: encode an account: %w", err)
		}
		out.Write(encoded)
		out.WriteByte('\n')
	}
	return []byte(out.String()), nil
}

// SortAccounts orders a pool by email, so the rotation starts from the same
// place on every start and the dashboard lists the accounts predictably.
func SortAccounts(accounts []Account) {
	sort.SliceStable(accounts, func(i, j int) bool {
		return accounts[i].Email < accounts[j].Email
	})
}
