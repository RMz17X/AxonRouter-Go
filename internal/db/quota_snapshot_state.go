package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// QuotaSnapshotState is one connection's last observed quota row.
//
// It is a snapshot, not a ledger: every successful quota read rewrites the
// rows it produced for that connection. A quota name that disappears
// upstream keeps its last row — with a stale updatedAt, which is how the
// dashboard tells "gone" from "never read".
type QuotaSnapshotState struct {
	ConnectionID string
	Provider     string
	QuotaName    string
	Used         float64
	Total        float64
	Remaining    sql.NullFloat64
	RemainingPct sql.NullFloat64
	ResetAt      string
	Plan         string
	UpdatedAt    time.Time
}

// QuotaSnapshotRow is one quota row to store.
//
// A nil Remaining or RemainingPct means "not known": the upstream did not
// report the amount, or the row is an amount rather than a window (a
// credits balance has a total but no percentage of it).
type QuotaSnapshotRow struct {
	QuotaName    string
	Used         float64
	Total        float64
	Remaining    *float64
	RemainingPct *float64
	ResetAt      string
}

// EnsureQuotaSnapshotStateTable creates the snapshot table when absent.
// Safe to call on every startup; the index is created idempotently too.
func EnsureQuotaSnapshotStateTable(conn *sql.DB) error {
	if conn == nil {
		return fmt.Errorf("quota snapshot state: nil db")
	}
	_, err := conn.Exec(`CREATE TABLE IF NOT EXISTS quotaSnapshotState (
		connectionId TEXT NOT NULL,
		provider     TEXT NOT NULL,
		quotaName    TEXT NOT NULL,
		used         REAL NOT NULL DEFAULT 0,
		total        REAL NOT NULL DEFAULT 0,
		remaining    REAL,
		remainingPct REAL,
		resetAt      TEXT NOT NULL DEFAULT '',
		plan         TEXT NOT NULL DEFAULT '',
		updatedAt    TEXT NOT NULL,
		PRIMARY KEY (connectionId, quotaName)
	)`)
	if err != nil {
		return fmt.Errorf("quota snapshot state: create table: %w", err)
	}
	_, err = conn.Exec(`CREATE INDEX IF NOT EXISTS idx_qss_provider_pct
		ON quotaSnapshotState(provider, remainingPct)`)
	if err != nil {
		return fmt.Errorf("quota snapshot state: create index: %w", err)
	}
	// The remaining sort reads one connection's binding window at a time,
	// and this index answers that aggregate without reading the account's
	// whole window set — see quotaSnapshotOrderJoin for the measurement
	// that made the ordering shape this index.
	_, err = conn.Exec(`CREATE INDEX IF NOT EXISTS idx_qss_conn_pct
		ON quotaSnapshotState(connectionId, remainingPct)`)
	if err != nil {
		return fmt.Errorf("quota snapshot state: create connection index: %w", err)
	}
	return nil
}

// EnsureQuotaSnapshotStateTable on Repo delegates to the connection helper.
func (r *Repo) EnsureQuotaSnapshotStateTable() error {
	if r == nil || r.db == nil {
		return fmt.Errorf("quota snapshot state: nil repo")
	}
	return EnsureQuotaSnapshotStateTable(r.db)
}

// UpsertQuotaSnapshots writes one connection's quota rows in a single
// statement.
//
// The batch is the point: one quota read can return a dozen windows, and a
// statement per window would be a dozen round trips on the dashboard's hot
// path. The write is keyed by (connectionId, quotaName), so a re-read of
// the same window replaces the old row instead of adding one.
func (r *Repo) UpsertQuotaSnapshots(ctx context.Context, connectionID, provider, plan string, rows []QuotaSnapshotRow) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("upsert quota snapshots: nil repo")
	}
	if strings.TrimSpace(connectionID) == "" {
		return fmt.Errorf("upsert quota snapshots: empty connection id")
	}
	if strings.TrimSpace(provider) == "" {
		return fmt.Errorf("upsert quota snapshots: empty provider")
	}
	if len(rows) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var sb strings.Builder
	sb.WriteString(`INSERT INTO quotaSnapshotState (connectionId, provider, quotaName, used, total, remaining, remainingPct, resetAt, plan, updatedAt) VALUES `)
	args := make([]any, 0, len(rows)*10)
	for i, row := range rows {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString("(?,?,?,?,?,?,?,?,?,?)")
		args = append(args,
			connectionID,
			provider,
			row.QuotaName,
			row.Used,
			row.Total,
			nullFloat(row.Remaining),
			nullFloat(row.RemainingPct),
			row.ResetAt,
			plan,
			now,
		)
	}
	sb.WriteString(` ON CONFLICT(connectionId, quotaName) DO UPDATE SET
		provider = excluded.provider,
		used = excluded.used,
		total = excluded.total,
		remaining = excluded.remaining,
		remainingPct = excluded.remainingPct,
		resetAt = excluded.resetAt,
		plan = excluded.plan,
		updatedAt = excluded.updatedAt`)
	if _, err := r.ExecContext(ctx, sb.String(), args...); err != nil {
		return fmt.Errorf("upsert quota snapshots %s: %w", connectionID, err)
	}
	return nil
}

// QuotaSnapshots returns the stored quota rows of one connection, ordered by
// quota name.
func (r *Repo) QuotaSnapshots(ctx context.Context, connectionID string) ([]QuotaSnapshotState, error) {
	if r == nil || r.db == nil {
		return nil, fmt.Errorf("quota snapshots: nil repo")
	}
	if strings.TrimSpace(connectionID) == "" {
		return nil, fmt.Errorf("quota snapshots: empty connection id")
	}
	rows, err := r.QueryContext(ctx, `SELECT connectionId, provider, quotaName, used, total, remaining, remainingPct, resetAt, plan, updatedAt
		FROM quotaSnapshotState WHERE connectionId = ? ORDER BY quotaName`, connectionID)
	if err != nil {
		return nil, fmt.Errorf("quota snapshots: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]QuotaSnapshotState, 0, 8)
	for rows.Next() {
		var s QuotaSnapshotState
		var updated string
		if err := rows.Scan(&s.ConnectionID, &s.Provider, &s.QuotaName, &s.Used, &s.Total,
			&s.Remaining, &s.RemainingPct, &s.ResetAt, &s.Plan, &updated); err != nil {
			return nil, fmt.Errorf("quota snapshots: scan: %w", err)
		}
		if t, err := time.Parse(time.RFC3339, updated); err == nil {
			s.UpdatedAt = t
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("quota snapshots: %w", err)
	}
	return out, nil
}

// QuotaSnapshotOrderClause returns the join and the ordering expression the
// remaining sort uses, for the given sort mode.
//
// It is exported so the plan test can build the very statement the page
// query builds: a test that hardcodes its own copy of the SQL would keep
// passing after the ordering changed underneath it.
func QuotaSnapshotOrderClause(sort string) (join, orderBy string) {
	return quotaSnapshotOrderJoin, quotaSnapshotOrderBy(sort)
}

// quotaSnapshotOrderJoin brings each connection's binding window into the
// page query.
//
// The binding window is the connection's SMALLEST remaining percentage: an
// account with one window at 90% and one at 12% can serve 12% more of the
// work, so 12% is what the order ranks on.
//
// The join is a LEFT JOIN LATERAL on purpose. Two properties matter:
//
//   - It is a LEFT JOIN, so a connection whose quota was never read has no
//     snapshot row at all and must still stay in the list — as the last
//     one, because an unknown remaining amount is not a zero one.
//   - It is LATERAL over an index, not a grouped subquery. The grouped
//     form ("GROUP BY connectionId") is a sequential scan of the whole
//     snapshot table on every page request, and that table holds one row
//     per quota window per account, so it grows with the fleet. Measured
//     on the scratch database with 6,269 accounts and 376,134 snapshot
//     rows: the grouped form took 367 ms (Seq Scan on
//     quotaSnapshotState), the LATERAL form 40 ms (Index Only Scan on
//     idx_qss_conn_pct), and the gap grows with the table.
//
// The per-connection aggregate is answered by the index
// (connectionId, remainingPct): the minimum of a group is the first entry
// the index yields for that connection, so the probe stops at one row
// instead of reading the account's whole window set.
const quotaSnapshotOrderJoin = " LEFT JOIN LATERAL (SELECT MIN(q.remainingPct) AS minRemainingPct FROM quotaSnapshotState q WHERE q.connectionId = providerConnections.id) qss ON true"

// quotaSnapshotOrderBy renders the ordering expression paired with the join
// above. NULLS LAST applies in both directions: a connection whose
// remaining amount is unknown sorts behind every connection with a known
// one, in both directions.
func quotaSnapshotOrderBy(sort string) string {
	if sort == SortRemainingAsc {
		return "qss.minRemainingPct ASC NULLS LAST"
	}
	return "qss.minRemainingPct DESC NULLS LAST"
}

// nullFloat converts an optional amount into the nullable column value the
// database stores. A nil pointer is SQL NULL, not a zero.
func nullFloat(v *float64) sql.NullFloat64 {
	if v == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *v, Valid: true}
}
