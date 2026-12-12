package lebrel

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	json "encoding/json/v2"
)

// The per-account connection row.
//
// The lebrel pool used to live in ONE connection row: the row carried every
// session account in `providerSpecificData.lebrelAccounts`, and the dashboard
// showed that row as "1 connection" while the operator owned thirty-five
// accounts. Every other provider's accounts are separate rows, and the
// selector, the rotation, the stats and the badges all work on rows — so the
// pool had to become rows.
//
// One account, one row. The row id is derived from the account's email, so
// the same account always lands on the same row: the sync can update it in
// place instead of piling up a second row for an account it already has, and
// a restart finds the counters where they were.
//
// The id is a hash and not the email itself. A row id travels through URLs,
// log lines and the agent-facing API, and an email is an identity the
// operator may not want echoed into a trace; the row's `name` and `email`
// columns carry the address for the dashboard.

// AccountRowID is the connection-row id of one account.
//
// The email is the account's identity, and the row id is a stable hash of it:
// lowercased and trimmed, so two spellings of the same address cannot end up
// on two rows. The hash is truncated to 12 hex characters — 48 bits, which is
// far more than the tens of accounts an operator holds, and short enough to
// read in a log line.
func AccountRowID(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return "lebrel-" + hex.EncodeToString(sum[:])[:12]
}

// NextReset is the next UTC midnight: when the daily allowances come back.
//
// The upstream resets the chat and picture allowances at 00:00 UTC, and the
// gateway's own counters roll on the same boundary (Account.RollDay). A row
// that spent its allowance is therefore parked until exactly this instant —
// not "in an hour", and not "tomorrow, some time".
func NextReset(now time.Time) time.Time {
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
}

// AccountSummary renders one account as the non-secret facts the dashboard
// shows.
//
// It is deliberately a summary and not the account: the session cookie, the
// password and the inference key never leave the row they are stored in. What
// the operator needs to see is the account's address, how much of today's
// allowance is spent, and when the session was issued — that is what this
// carries.
//
// The counters are the day's counts: an allowance that resets at 00:00 UTC
// shows 0 used at 00:00:01, not yesterday's total.
func AccountSummary(a Account, now time.Time) map[string]any {
	// Exhausted rolls the day first, so the counts below are today's.
	exhausted := a.Exhausted(now)
	imagesExhausted := a.ImagesExhausted(now)
	return map[string]any{
		"email":            a.Email,
		"turnsUsed":        a.TurnsUsed,
		"turnsLimit":       TurnsPerDay,
		"imagesUsed":       a.ImagesUsed,
		"imagesLimit":      ImagesPerDay,
		"day":              a.Day,
		"sessionUpdatedAt": a.SessionUpdatedAt,
		"deadAt":           a.DeadAt,
		"dead":             a.IsDead(),
		"exhausted":        exhausted,
		"imagesExhausted":  imagesExhausted,
		"resetAt":          NextReset(now).Format(time.RFC3339),
	}
}

// AccountsKey is the connection-data field that carries a native Lebrel
// account pool.
//
// It is the executor's own field name (executor.LebrelAccountsKey), spelled
// out here so the packages that must not depend on the executor — the
// database layer and the dashboard — can read and write the same shape
// without importing it.
const AccountsKey = "lebrelAccounts"

// EncodeRowData renders one account as the connection data of its own row.
//
// The account travels in the executor's own shape, so the native lane reads
// it back with LebrelAccountsFromConnData and needs no second parser: a row
// with a single-element array is a pool of one, and the executor's rotation,
// its counters and its persistence keep working exactly as they did when the
// pool lived in one row.
//
// The row carries the account's own counters, so the pool of one starts from
// the allowance the account has already spent today.
func EncodeRowData(account Account) (string, error) {
	entry := map[string]any{
		"email":      account.Email,
		"password":   account.Password,
		"cookies":    account.Cookies,
		"apiKey":     account.APIKey,
		"turnsUsed":  account.TurnsUsed,
		"day":        account.Day,
		"imagesUsed": account.ImagesUsed,
		"imageDay":   account.ImageDay,
	}
	// The freshness marker and the death mark travel with the account they
	// describe: an account that was signed in before the last sync must not
	// lose its marker, and a dead account must not come back.
	if account.SessionUpdatedAt != "" {
		entry[SessionUpdatedAtField] = account.SessionUpdatedAt
	}
	if account.DeadAt != "" {
		entry[DeadAtField] = account.DeadAt
	}
	encoded, err := json.Marshal(map[string]any{
		"providerSpecificData": map[string]any{
			AccountsKey: []any{entry},
		},
	})
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// DecodeRowAccount reads one account out of a stored row.
//
// It is the inverse of EncodeRowData: a row that carries no readable account
// is reported as absent rather than as an empty account, so a corrupt row
// does not masquerade as a working account.
func DecodeRowAccount(data string) (Account, bool) {
	if data == "" {
		return Account{}, false
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return Account{}, false
	}
	psd, _ := raw["providerSpecificData"].(map[string]any)
	if psd == nil {
		return Account{}, false
	}
	accounts, err := AccountsFromConnData(psd)
	if err != nil || len(accounts) == 0 {
		return Account{}, false
	}
	return accounts[0], true
}

// AccountsFromConnData reads the account list out of a connection's
// provider-specific data.
//
// It is the reader for the shape the rows are written in, shared by the
// dashboard and the database layer so a row written by one is read by the
// other. The executor has its own reader for the serving path; the two read
// the same field.
func AccountsFromConnData(psd map[string]any) ([]Account, error) {
	if len(psd) == 0 {
		return nil, nil
	}
	raw, ok := psd[AccountsKey]
	if !ok || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, nil
	}
	accounts := make([]Account, 0, len(items))
	for _, item := range items {
		account, ok := AccountFromMap(item)
		if !ok || account.Email == "" {
			continue
		}
		accounts = append(accounts, account)
	}
	return accounts, nil
}

// PoolAccountsFromConnData reads the account list out of a connection's
// provider-specific data, accepting every shape the field has ever held.
//
// The rows carry a single-element array, but a row written by the pool era
// carries the whole pool, and an operator may have pasted the bridge's
// account file as plain text. All three are read here, so a row that has not
// been migrated yet still serves.
func PoolAccountsFromConnData(psd map[string]any) ([]Account, error) {
	if len(psd) == 0 {
		return nil, nil
	}
	raw, ok := psd[AccountsKey]
	if !ok || raw == nil {
		return nil, nil
	}
	switch typed := raw.(type) {
	case []any:
		accounts := make([]Account, 0, len(typed))
		for _, item := range typed {
			account, ok := AccountFromMap(item)
			if !ok {
				continue
			}
			accounts = append(accounts, account)
		}
		return accounts, nil
	case []Account:
		return typed, nil
	case string:
		return ParseAccountsJSONL([]byte(typed))
	}
	return nil, fmt.Errorf("lebrel: the connection's account pool has an unexpected shape")
}
