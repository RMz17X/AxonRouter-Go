package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/providers"
)

// The Lebrel per-account connection rows.
//
// The lebrel pool used to live in ONE connection row: the row carried every
// session account in providerSpecificData.lebrelAccounts, and the dashboard
// showed that row as "1 connection" while the operator owned thirty-five
// accounts. Every other provider's accounts are separate rows, and the
// selector, the rotation, the stats and the badges all work on rows — so the
// pool had to become rows.
//
// One account, one row. The row id is a stable hash of the account's email
// (lebrel.AccountRowID), so the same account always lands on the same row:
// the sync can update it in place instead of piling up a second row for an
// account it already has, and a restart finds the counters where they were.
//
// The row carries the account in the executor's own shape, so the native
// lane needs no change: a row with a single-element account array is a pool
// of one, and the executor's rotation, its counters and its persistence keep
// working exactly as they did.

// LebrelAccountRow is one lebrel session account as its own connection row.
type LebrelAccountRow struct {
	// ID is the row's connection id: a stable hash of the account's email.
	ID string
	// Email is the account's address. It is the row's email column and the
	// operator's identity for it.
	Email string
	// Name is the row's display name. It defaults to the account's address,
	// which is what the operator recognises.
	Name string
	// Account is the account itself, credentials included. It never leaves
	// the row it is stored in.
	Account lebrel.Account
}

// displayName is the row's display name, defaulting to the address.
func (row LebrelAccountRow) displayName() string {
	if row.Name != "" {
		return row.Name
	}
	return row.Email
}

// UpsertLebrelAccountRow writes one account's row, creating it when it does
// not exist and replacing its payload when it does.
//
// The write is a single statement so a sync of ninety accounts costs ninety
// statements, not ninety round trips of a read followed by a write.
//
// The row's auth type is the taxonomy's session kind, never "apikey": the
// credential is a browser session, and calling it an API key is what put
// "API Key" on the operator's session accounts.
//
// The row's counters and markers come from the account, so a sync that
// carries a fresher session or a newer death mark replaces the old one.
func (r *Repo) UpsertLebrelAccountRow(ctx context.Context, row LebrelAccountRow) error {
	if row.ID == "" || row.Account.Email == "" {
		return fmt.Errorf("upsert lebrel account row: the row needs an id and an email")
	}
	data, err := lebrel.EncodeRowData(row.Account)
	if err != nil {
		return fmt.Errorf("upsert lebrel account row %s: encode the account: %w", row.ID, err)
	}
	now := nowUTC()
	_, err = r.ExecContext(ctx, `
		INSERT INTO providerConnections (id, provider, authType, name, email, isActive, data, createdAt, updatedAt)
		VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			name = excluded.name,
			email = excluded.email,
			data = excluded.data,
			updatedAt = excluded.updatedAt`,
		row.ID, providers.LebrelID, providers.AuthTypeSessions, row.displayName(), row.Email, data, now, now)
	if err != nil {
		return fmt.Errorf("upsert lebrel account row %s: %w", row.ID, err)
	}
	r.invalidateProviderConnections()
	return nil
}

// UpsertLebrelAccountRows writes every account's row in ONE transaction.
//
// The sync replaces the whole pool, so a partial write would leave the
// operator with half the old pool and half the new one — and a row whose
// cookie is stale but whose counters are new is worse than no row at all.
// Either the batch lands or none of it does (the SetKVMany precedent).
func (r *Repo) UpsertLebrelAccountRows(ctx context.Context, rows []LebrelAccountRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("upsert lebrel account rows: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := nowUTC()
	for _, row := range rows {
		if row.ID == "" || row.Account.Email == "" {
			return fmt.Errorf("upsert lebrel account rows: the row needs an id and an email")
		}
		data, err := lebrel.EncodeRowData(row.Account)
		if err != nil {
			return fmt.Errorf("upsert lebrel account row %s: encode the account: %w", row.ID, err)
		}
		if _, err := tx.ExecContext(ctx, r.Rebind(`
			INSERT INTO providerConnections (id, provider, authType, name, email, isActive, data, createdAt, updatedAt)
			VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET
				name = excluded.name,
				email = excluded.email,
				data = excluded.data,
				updatedAt = excluded.updatedAt`),
			row.ID, providers.LebrelID, providers.AuthTypeSessions, row.displayName(), row.Email, data, now, now); err != nil {
			return fmt.Errorf("upsert lebrel account row %s: %w", row.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("upsert lebrel account rows: %w", err)
	}
	r.invalidateProviderConnections()
	return nil
}

// DeleteLebrelAccountRows removes the rows that are no longer in the pool.
//
// The sync is the pool's authority: an account that disappeared from the
// payload disappeared from the pool, so its row has to go. A row left
// behind would keep serving a session the operator already retired.
//
// The delete is scoped to the rows the caller names, so a bridge connection
// (a row with a bridge URL and no account) is never touched.
func (r *Repo) DeleteLebrelAccountRows(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete lebrel account rows: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, r.Rebind(
			`DELETE FROM providerConnections WHERE id = ? AND provider = ?`),
			id, providers.LebrelID); err != nil {
			return fmt.Errorf("delete lebrel account row %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("delete lebrel account rows: %w", err)
	}
	r.invalidateProviderConnections()
	return nil
}

// ListLebrelAccountRowIDs returns the ids of the rows that carry a lebrel
// account.
//
// It is the read side of the sync's removal step: the rows that hold an
// account and are not in the incoming payload are the ones to remove. The
// rows are read by their ids only — no payload, so no credential crosses
// this boundary.
func (r *Repo) ListLebrelAccountRowIDs(ctx context.Context) ([]string, error) {
	rows, err := r.QueryContext(ctx, `SELECT id FROM providerConnections WHERE provider = ?`, providers.LebrelID)
	if err != nil {
		return nil, fmt.Errorf("list lebrel account rows: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list lebrel account rows: scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list lebrel account rows: %w", err)
	}
	return ids, nil
}

// MigrateLebrelPoolToPerAccountRows rewrites the lebrel pool row into one
// row per session account.
//
// It is idempotent: a row that already carries a single account is left
// alone, and a pool row that has already been split is skipped. A failure
// is logged by the caller and does not block startup — the operator can run
// the import or the sync again, which writes the same rows.
//
// The pool row is NOT deleted when the split fails halfway: the accounts it
// carries are still the only copy of those credentials, and dropping them
// would destroy accounts the operator paid for.
func MigrateLebrelPoolToPerAccountRows(conn *sql.DB) error {
	if conn == nil {
		return fmt.Errorf("migrate lebrel pool rows: nil db")
	}
	rows, err := conn.Query(rebindQuery(
		`SELECT id, name, data FROM providerConnections WHERE provider = ?`), providers.LebrelID)
	if err != nil {
		return fmt.Errorf("migrate lebrel pool rows: %w", err)
	}
	type poolRow struct {
		id   string
		name string
		data string
	}
	var pools []poolRow
	for rows.Next() {
		var row poolRow
		if err := rows.Scan(&row.id, &row.name, &row.data); err != nil {
			_ = rows.Close()
			return fmt.Errorf("migrate lebrel pool rows: scan: %w", err)
		}
		pools = append(pools, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("migrate lebrel pool rows: %w", err)
	}
	_ = rows.Close()

	now := time.Now().UTC().Format(time.RFC3339)
	for _, pool := range pools {
		accounts, ok := lebrelPoolAccountsFromData(pool.data)
		if !ok || len(accounts) == 0 {
			// A bridge row (a base URL and no accounts) or a row that
			// carries nothing: it is not a pool, so there is nothing to
			// split.
			continue
		}
		if len(accounts) == 1 {
			// Already one account per row: the split is done.
			continue
		}
		for _, account := range accounts {
			id := lebrel.AccountRowID(account.Email)
			data, err := lebrel.EncodeRowData(account)
			if err != nil {
				return fmt.Errorf("migrate lebrel pool %s: encode account %s: %w", pool.id, account.Email, err)
			}
			name := account.Email
			if _, err := conn.Exec(rebindQuery(`
				INSERT INTO providerConnections (id, provider, authType, name, email, isActive, data, createdAt, updatedAt)
				VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?)
				ON CONFLICT (id) DO UPDATE SET
					name = excluded.name,
					email = excluded.email,
					data = excluded.data,
					updatedAt = excluded.updatedAt`),
				id, providers.LebrelID, providers.AuthTypeSessions, name, account.Email, data, now, now); err != nil {
				return fmt.Errorf("migrate lebrel pool %s: write account %s: %w", pool.id, account.Email, err)
			}
		}
		// The pool row is dropped only after every account row exists:
		// it holds the only copy of the credentials until then.
		if _, err := conn.Exec(rebindQuery(`DELETE FROM providerConnections WHERE id = ?`), pool.id); err != nil {
			return fmt.Errorf("migrate lebrel pool %s: drop the pool row: %w", pool.id, err)
		}
	}
	return nil
}

// lebrelPoolAccountsFromData reads the accounts out of a stored row's data.
//
// It reports false for a row that carries no readable account, so a bridge
// row is never mistaken for a pool.
func lebrelPoolAccountsFromData(data string) ([]lebrel.Account, bool) {
	if data == "" {
		return nil, false
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(data), &raw); err != nil || raw == nil {
		return nil, false
	}
	psd, _ := raw["providerSpecificData"].(map[string]any)
	if psd == nil {
		return nil, false
	}
	accounts, err := lebrel.PoolAccountsFromConnData(psd)
	if err != nil || len(accounts) == 0 {
		return nil, false
	}
	return accounts, true
}
