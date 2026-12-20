package db

import (
	"database/sql"
	"fmt"
	"time"
)

// minimaxClaimState remembers, per provider connection, the last day a
// daily check-in reward was successfully claimed through this gateway
// (manual button, bulk claim, or the background scheduler).
//
// It exists because the only other source of "already claimed today" is
// a live upstream read of MiniMax's signin/status endpoint. That read
// fails often enough (expired token, upstream hiccup, rate limit) that
// the quota page kept falling back to "unknown" and rendering a Claim
// button on accounts that had in fact already claimed — the exact
// complaint this table fixes. A claim recorded here outlives upstream
// flakiness, so the status endpoint can answer "claimed" from one
// indexed row without touching the network.
//
// claimDate is stored as YYYY-MM-DD in WIB (UTC+7): MiniMax's own
// client protocol signs requests with timezone_offset -25200s, i.e.
// the check-in day rolls over on Jakarta midnight, so matching the
// day boundary to WIB is what keeps "claimed today" from being
// computed against the wrong day half the time.

// minimaxClaimDateLayout is the storage format of the claimDate column.
const minimaxClaimDateLayout = "2006-01-02"

// minimaxWIBLoc is the day-boundary zone for check-in dates. Fixed
// offset zone rather than time.LoadLocation("Asia/Jakarta"): the
// gateway binary must not depend on the host tzdata being installed.
var minimaxWIBLoc = time.FixedZone("WIB", 7*3600)

// MinimaxClaimDateToday returns today's check-in date string in WIB.
func MinimaxClaimDateToday() string {
	return MinimaxClaimDateAt(time.Now())
}

// MinimaxClaimDateAt formats t as the WIB check-in day (YYYY-MM-DD). The day
// rolls over at Jakarta midnight, which is the boundary the upstream sign-in
// protocol itself uses, so callers that key coordination on "the day being
// claimed" (the claim ledger, the cross-replica sweep lease) must derive it
// here rather than from the host's local zone or UTC.
func MinimaxClaimDateAt(t time.Time) string {
	return t.In(minimaxWIBLoc).Format(minimaxClaimDateLayout)
}

// EnsureMinimaxClaimStateTable creates the ledger when absent. Safe to
// call on every startup, same IF NOT EXISTS contract as the rest of
// the bootstrap. Kept out of pgCoreSchema() so the declarative defs
// file stays a mirror of the upstream schema; this table is an
// AxonRouter-only addition.
//
// The credits-balance columns are added after the create: a table that
// already exists from an older build keeps its rows, and the two new
// columns arrive with NULL on every existing row — an account whose
// balance has never been read stays "unknown" and sorts last until its
// first quota read.
func EnsureMinimaxClaimStateTable(conn *sql.DB) error {
	if conn == nil {
		return fmt.Errorf("minimax claim state: nil db")
	}
	_, err := conn.Exec(`CREATE TABLE IF NOT EXISTS minimaxClaimState (
		connectionId TEXT PRIMARY KEY,
		claimDate    TEXT NOT NULL,
		dayNo        INTEGER DEFAULT 0,
		points       INTEGER DEFAULT 0,
		updatedAt    TEXT NOT NULL
	)`)
	if err != nil {
		return fmt.Errorf("minimax claim state: create table: %w", err)
	}
	// Add-column-if-absent. The column probe reads the catalog rather than
	// parsing a driver error string, and an absent column is added — the
	// same additive contract the core schema bootstrap follows.
	for _, col := range []struct{ name, definition string }{
		{"creditBalance", "REAL"},
		{"creditBalanceAt", "TEXT"},
	} {
		exists, err := columnExistsOnDB(conn, "minimaxClaimState", col.name)
		if err != nil {
			return fmt.Errorf("minimax claim state: inspect column %s: %w", col.name, err)
		}
		if exists {
			continue
		}
		if _, err := conn.Exec(
			fmt.Sprintf("ALTER TABLE minimaxClaimState ADD COLUMN %s %s", col.name, col.definition),
		); err != nil {
			return fmt.Errorf("minimax claim state: add column %s: %w", col.name, err)
		}
	}
	return nil
}

// columnExistsOnDB reports whether a column is present on a table. The
// probe reads the catalog of the CURRENT schema rather than parsing a
// driver error string: a table created in a schema-pinned test schema
// is only visible in that schema's catalog, and the identifiers fold the
// same way the DDL folded them.
func columnExistsOnDB(conn *sql.DB, table, column string) (bool, error) {
	var exists bool
	err := conn.QueryRow(
		`SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = lower($1) AND column_name = lower($2)
		)`, table, column,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("inspect column %s.%s: %w", table, column, err)
	}
	return exists, nil
}

// EnsureMinimaxClaimStateTable on Repo delegates to the connection helper.
func (r *Repo) EnsureMinimaxClaimStateTable() error {
	if r == nil || r.db == nil {
		return fmt.Errorf("minimax claim state: nil repo")
	}
	return EnsureMinimaxClaimStateTable(r.db)
}

// RecordMiniMaxClaimed marks a connection as having claimed its daily
// reward. An upsert on purpose: a re-claim within the same day (or a
// correction with better streak data) replaces the earlier row rather
// than fighting a unique constraint.
func (r *Repo) RecordMiniMaxClaimed(connectionID string, dayNo, points int) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("record minimax claim: nil repo")
	}
	if connectionID == "" {
		return fmt.Errorf("record minimax claim: empty connection id")
	}
	date := MinimaxClaimDateToday()
	_, err := r.Exec(`INSERT INTO minimaxClaimState (connectionId, claimDate, dayNo, points, updatedAt)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (connectionId) DO UPDATE SET
			claimDate = EXCLUDED.claimDate,
			dayNo = EXCLUDED.dayNo,
			points = EXCLUDED.points,
			updatedAt = EXCLUDED.updatedAt`,
		connectionID, date, dayNo, points, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("record minimax claim %s: %w", connectionID, err)
	}
	return nil
}

// MinimaxClaimedToday reports whether the connection has a ledger row
// dated today (WIB). sql.ErrNoRows and any read failure both answer
// false — the caller then falls through to the live upstream read,
// which is the correct fail-open: the ledger may only ever skip an
// upstream call it is sure about, never claim one happened that did not.
func (r *Repo) MinimaxClaimedToday(connectionID string) (bool, int) {
	claimed, dayNo, _ := r.MinimaxClaimedTodayWithPoints(connectionID)
	return claimed, dayNo
}

// MinimaxClaimedTodayWithPoints reports whether the connection has a ledger row
// dated today (WIB) along with the recorded streak day number and points.
func (r *Repo) MinimaxClaimedTodayWithPoints(connectionID string) (bool, int, int) {
	if r == nil || r.db == nil || connectionID == "" {
		return false, 0, 0
	}
	var date string
	var dayNo, points int
	err := r.QueryRow(
		`SELECT claimDate, dayNo, points FROM minimaxClaimState WHERE connectionId = ?`,
		connectionID).Scan(&date, &dayNo, &points)
	if err != nil {
		return false, 0, 0
	}
	if date != MinimaxClaimDateToday() {
		return false, 0, 0
	}
	return true, dayNo, points
}

// GetMinimaxClaimPoints returns the latest recorded check-in points for a connection.
// Returns 0 if no record exists or points <= 0.
func (r *Repo) GetMinimaxClaimPoints(connectionID string) int {
	if r == nil || r.db == nil || connectionID == "" {
		return 0
	}
	var points int
	err := r.QueryRow(
		`SELECT points FROM minimaxClaimState WHERE connectionId = ?`,
		connectionID).Scan(&points)
	if err != nil {
		return 0
	}
	return points
}

// minimaxNeverClaimedDate is the claimDate a row written by a balance
// read carries when the connection has no ledger row yet.
//
// The ledger's claimDate is NOT NULL, so a balance write must supply a
// value — but it must NOT supply today's date: that is exactly what
// MinimaxClaimedToday and MinimaxClaimedTodayMap test for, and a
// never-claimed account carrying today's date would read as claimed
// (and would be skipped by the daily sweep). A date no day can equal
// keeps the balance row out of the claimed set while leaving the
// ledger's own columns untouched.
const minimaxNeverClaimedDate = "1970-01-01"

// RecordMiniMaxCreditBalance stores the credits balance the quota read
// just observed for one connection.
//
// It is deliberately a separate upsert from RecordMiniMaxClaimed: the
// check-in ledger and the credits balance are two different facts, and
// writing one must never overwrite the other. The claim columns are
// left exactly as they are — including on the row this insert creates,
// where dayNo and points stay 0 and the claimDate stays the
// never-claimed sentinel — so a balance read cannot make an account
// look like it claimed a reward it never claimed.
//
// A connection that never had a ledger row gets one here: the ledger's
// NOT NULL claimDate needs a value, and the never-claimed sentinel is
// the only honest one to invent.
func (r *Repo) RecordMiniMaxCreditBalance(connectionID string, balance float64) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("record minimax credit balance: nil repo")
	}
	if connectionID == "" {
		return fmt.Errorf("record minimax credit balance: empty connection id")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.Exec(`INSERT INTO minimaxClaimState
		(connectionId, claimDate, dayNo, points, creditBalance, creditBalanceAt, updatedAt)
		VALUES (?, ?, 0, 0, ?, ?, ?)
		ON CONFLICT (connectionId) DO UPDATE SET
			creditBalance = EXCLUDED.creditBalance,
			creditBalanceAt = EXCLUDED.creditBalanceAt,
			updatedAt = EXCLUDED.updatedAt`,
		connectionID, minimaxNeverClaimedDate, balance, now, now)
	if err != nil {
		return fmt.Errorf("record minimax credit balance %s: %w", connectionID, err)
	}
	return nil
}

// MiniMaxCreditBalances returns the last observed credits balance per
// connection, for one provider's connections.
//
// A connection with no stored balance (never read, or the read failed)
// is simply absent from the map — the caller reads "unknown" from the
// missing key rather than from a zero, because a zero balance and an
// unknown balance are not the same fact.
//
// It is one statement for the whole provider rather than a read per
// account: a provider can hold thousands of connections.
func (r *Repo) MiniMaxCreditBalances(provider string) map[string]float64 {
	out := make(map[string]float64)
	if r == nil || r.db == nil || provider == "" {
		return out
	}
	rows, err := r.Query(`SELECT pc.id, mcs.creditBalance
		FROM providerConnections pc
		JOIN minimaxClaimState mcs ON mcs.connectionId = pc.id
		WHERE pc.provider = ? AND mcs.creditBalance IS NOT NULL`, provider)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var balance float64
		if err := rows.Scan(&id, &balance); err == nil && id != "" {
			out[id] = balance
		}
	}
	return out
}

// MinimaxClaimedTodayMap returns a map of all connection IDs claimed today (WIB)
// mapped to their streak day number. Used to eliminate N+1 queries and avoid
// throttling pauses when processing already-claimed accounts in bulk sweeps.
func (r *Repo) MinimaxClaimedTodayMap() map[string]int {
	result := make(map[string]int)
	if r == nil || r.db == nil {
		return result
	}
	today := MinimaxClaimDateToday()
	rows, err := r.Query(`SELECT connectionId, dayNo FROM minimaxClaimState WHERE claimDate = ?`, today)
	if err != nil {
		return result
	}
	defer rows.Close()

	for rows.Next() {
		var id string
		var dayNo int
		if err := rows.Scan(&id, &dayNo); err == nil && id != "" {
			result[id] = dayNo
		}
	}
	return result
}
