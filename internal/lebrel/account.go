package lebrel

import (
	json "encoding/json/v2"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// TurnsPerDay is the free allowance: 20 chat turns per account per day,
// reset at 00:00 UTC.
const TurnsPerDay = 20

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
	// TurnsUsed is how many turns this account spent today.
	TurnsUsed int `json:"turnsUsed,omitempty"`
	// Day is the UTC day (YYYY-MM-DD) the turn counter belongs to. A
	// different day resets the counter.
	Day string `json:"day,omitempty"`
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

// RollDay resets the turn counter when the UTC day changed.
//
// The allowance resets at 00:00 UTC, so the day boundary is the UTC day, not
// the local one.
func (a *Account) RollDay(now time.Time) {
	today := now.UTC().Format("2006-01-02")
	if a.Day != today {
		a.Day = today
		a.TurnsUsed = 0
	}
}

// NoteTurn counts one spent turn against the account.
func (a *Account) NoteTurn(now time.Time) {
	a.RollDay(now)
	a.TurnsUsed++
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
	for lineNo, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var raw struct {
			Email     string            `json:"email"`
			Password  string            `json:"password"`
			Cookies   map[string]string `json:"cookies"`
			APIKey    string            `json:"api_key"`
			JWT       string            `json:"jwt"`
			TurnsUsed int               `json:"turns_used"`
			Day       string            `json:"day"`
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
			Email:     email,
			Password:  raw.Password,
			Cookies:   raw.Cookies,
			APIKey:    raw.APIKey,
			TurnsUsed: raw.TurnsUsed,
			Day:       raw.Day,
		})
		_ = lineNo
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
			"email":      account.Email,
			"password":   account.Password,
			"cookies":    account.Cookies,
			"api_key":    account.APIKey,
			"turns_used": account.TurnsUsed,
			"day":        account.Day,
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
