package db

import (
	"axonrouter/proxy/internal/models"
	"context"
	json "encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"
)

// UpdateProviderConnection updates a provider connection's name, priority, isActive, data, and updatedAt.
// priority is a pointer so a NULL priority stays NULL: coercing it to 0 would
// sort the row ahead of every other account (priority 0 beats every positive
// rank) and silently promote it to the top of the rotation.
func (r *Repo) UpdateProviderConnection(id string, name string, priority *int, isActive bool, data string) error {
	activeInt := 0
	if isActive {
		activeInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var nameVal any
	if name != "" {
		nameVal = name
	}
	_, err := r.Exec(
		`UPDATE providerConnections SET name = ?, priority = ?, isActive = ?, data = ?, updatedAt = ? WHERE id = ?`,
		nameVal, priority, activeInt, data, now, id,
	)
	if err != nil {
		return fmt.Errorf("update provider connection %s: %w", id, err)
	}
	r.invalidateProviderConnections()
	return nil
}

// UpdateConnectionData updates only the data payload and updatedAt.
// Background writers (token refresh, node sync, probe persist) must use this:
// a full-row update writes back the name/isActive/priority they read before the
// write, which reverts a reorder or a toggle the user just performed.
func (r *Repo) UpdateConnectionData(id string, data string) error {
	now := nowUTC()
	if _, err := r.Exec(
		`UPDATE providerConnections SET data = ?, updatedAt = ? WHERE id = ?`,
		data, now, id,
	); err != nil {
		return fmt.Errorf("update connection data %s: %w", id, err)
	}
	r.invalidateProviderConnections()
	return nil
}

// DeleteProviderConnection deletes a provider connection by its ID.
func (r *Repo) DeleteProviderConnection(id string) error {
	_, err := r.Exec(`DELETE FROM providerConnections WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete provider connection %s: %w", id, err)
	}
	r.invalidateProviderConnections()
	return nil
}

// SetConnectionStatus updates the isActive status and updatedAt of a provider connection.
func (r *Repo) SetConnectionStatus(id string, isActive bool) error {
	now := time.Now().UTC().Format(time.RFC3339)
	var err error
	if isActive {
		_, err = r.Exec(
			`UPDATE providerConnections
			 SET isActive = 1,
			     data = `+jsonSetExpr("data",
				jsonSetPairAt(jsonStringLiteral("active"), "status"),
				jsonSetPairAt(jsonStringLiteral("active"), "testStatus"),
				jsonSetPairAt(jsonNullSQLValue(), "lastError"),
				jsonSetPairAt(jsonNullSQLValue(), "disabledReason"),
				jsonSetPairAt(jsonNullSQLValue(), "disabledAt"),
				jsonSetPairAt(jsonNullSQLValue(), "oauthLockedUntil"),
				jsonSetPairAt(jsonNullSQLValue(), keyOAuthLockEligibleAt),
				jsonSetPairAt(jsonIntLiteral(0), "oauthFailureCount"),
			)+`,
			     updatedAt = ?
			 WHERE id = ?`,
			now, id,
		)
	} else {
		_, err = r.Exec(
			`UPDATE providerConnections
			 SET isActive = 0,
			     data = `+jsonSetExpr("data",
				jsonSetPairAt(jsonStringLiteral("disabled"), "status"),
				jsonSetPairAt(jsonStringLiteral("disabled"), "testStatus"),
			)+`,
			     updatedAt = ?
			 WHERE id = ?`,
			now, id,
		)
	}
	if err != nil {
		return fmt.Errorf("set connection status %s: %w", id, err)
	}
	r.invalidateProviderConnections()
	return nil
}

// SetProviderConnectionsActive flips every connection of one provider to
// the given active state in a single statement.
//
// The dashboard's per-provider toggle used to issue one PUT per connection.
// A provider with a thousand-plus accounts (Cloudflare AI in the media
// pool) turned one click into a thousand sequential HTTP round trips, which
// parked the browser for minutes and could leave the pool half-toggled when
// the tab was closed mid-flight. The statement here is one write over the
// provider's whole pool, so the toggle is atomic by construction.
//
// The data blob is updated in the same statement, mirroring the per-row
// SetConnectionStatus: the status/testStatus pair is what the dashboard
// reads back, and a row whose isActive says "active" while its blob still
// says "disabled" renders as a broken account in every list.
func (r *Repo) SetProviderConnectionsActive(provider string, isActive bool) (int64, error) {
	return r.SetConnectionsActive(provider, nil, isActive)
}

// SetConnectionsActive flips one provider's whole pool, or only the listed
// connections of that provider, in a single statement. The provider predicate
// is not optional: an id list from another provider must never be reachable
// through this call.
func (r *Repo) SetConnectionsActive(provider string, ids []string, isActive bool) (int64, error) {
	now := time.Now().UTC().Format(time.RFC3339)

	var query string
	var args []any
	var where string
	var whereArgs []any
	if isActive {
		query = `UPDATE providerConnections
		 SET isActive = 1,
		     data = ` + jsonSetExpr("data",
			jsonSetPairAt(jsonStringLiteral("active"), "status"),
			jsonSetPairAt(jsonStringLiteral("active"), "testStatus"),
			jsonSetPairAt(jsonNullSQLValue(), "lastError"),
			jsonSetPairAt(jsonNullSQLValue(), "disabledReason"),
			jsonSetPairAt(jsonNullSQLValue(), "disabledAt"),
			jsonSetPairAt(jsonNullSQLValue(), "oauthLockedUntil"),
			jsonSetPairAt(jsonNullSQLValue(), keyOAuthLockEligibleAt),
			jsonSetPairAt(jsonIntLiteral(0), "oauthFailureCount"),
		) + `,
		     updatedAt = ?
		 WHERE provider = ?`
		args = append(args, now, provider)
		where, whereArgs = idsPredicate(ids)
		query += where
		args = append(args, whereArgs...)
	} else {
		query = `UPDATE providerConnections
		 SET isActive = 0,
		     data = ` + jsonSetExpr("data",
			jsonSetPairAt(jsonStringLiteral("disabled"), "status"),
			jsonSetPairAt(jsonStringLiteral("disabled"), "testStatus"),
		) + `,
		     updatedAt = ?
		 WHERE provider = ?`
		args = append(args, now, provider)
		where, whereArgs = idsPredicate(ids)
		query += where
		args = append(args, whereArgs...)
	}

	res, err := r.Exec(r.Rebind(query), args...)
	if err != nil {
		return 0, fmt.Errorf("set provider connections active %s: %w", provider, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		// The write landed; only the count is unavailable. The caller
		// treats a zero count as "nothing to do", so reporting it as
		// an error would fail a toggle that actually succeeded.
		affected = 0
	}
	r.invalidateProviderConnections()
	return affected, nil
}

// idsPredicate narrows the update to an explicit id list, one placeholder per
// id. An empty list is the whole provider, so the caller's "select all" and
// "select these five" share one statement shape.
func idsPredicate(ids []string) (string, []any) {
	if len(ids) == 0 {
		return "", nil
	}
	args := make([]any, 0, len(ids))
	var b strings.Builder
	b.WriteString(" AND id IN (?")
	args = append(args, ids[0])
	for _, id := range ids[1:] {
		b.WriteString(",?")
		args = append(args, id)
	}
	b.WriteString(")")
	return b.String(), args
}

// SetConnectionPriority updates the priority and updatedAt of a provider connection.
func (r *Repo) SetConnectionPriority(id string, priority int) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.Exec(
		`UPDATE providerConnections SET priority = ?, updatedAt = ? WHERE id = ?`,
		priority, now, id,
	)
	if err != nil {
		return fmt.Errorf("set connection priority %s: %w", id, err)
	}
	r.invalidateProviderConnections()
	return nil
}

// ReorderProviderConnections atomically moves one connection within its
// provider's pool and renumbers the whole pool to a contiguous 1..N sequence.
//
// The dashboard previously reordered with two independent full-row PUTs. That
// has no cross-row transaction, so a partial failure left two rows sharing a
// priority — and a stable sort over tied priorities then made every later swap
// a literal no-op, permanently bricking the pair. Doing the swap plus the
// renumber in one transaction makes partial failure impossible, and
// normalising to 1..N also repairs any duplicates left behind by older data.
// direction is -1 to move the row up and +1 to move it down.
func (r *Repo) ReorderProviderConnections(provider, id string, direction int) error {
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("reorder %s/%s: begin transaction: %w", provider, id, err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(
		r.Rebind(`SELECT id FROM providerConnections WHERE provider = ?
		 ORDER BY CASE WHEN priority IS NULL THEN 999999 ELSE priority END ASC, updatedAt DESC, id ASC`),
		provider,
	)
	if err != nil {
		return fmt.Errorf("reorder %s/%s: read pool: %w", provider, id, err)
	}
	var order []string
	for rows.Next() {
		var rowID string
		if scanErr := rows.Scan(&rowID); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("reorder %s/%s: scan pool: %w", provider, id, scanErr)
		}
		order = append(order, rowID)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("reorder %s/%s: read pool: %w", provider, id, err)
	}
	_ = rows.Close()

	idx := slices.Index(order, id)
	if idx < 0 {
		return fmt.Errorf("reorder %s/%s: connection not found in provider pool", provider, id)
	}
	target := idx + direction
	if target < 0 || target >= len(order) {
		// Already at the edge: still renumber, so a pool carrying stale or
		// duplicate priorities is normalised even on a no-move request.
		target = idx
	} else {
		order[idx], order[target] = order[target], order[idx]
	}

	now := time.Now().UTC().Format(time.RFC3339)
	for i, rowID := range order {
		if _, err = tx.Exec(
			r.Rebind(`UPDATE providerConnections SET priority = ?, updatedAt = ? WHERE id = ?`),
			i+1, now, rowID,
		); err != nil {
			return fmt.Errorf("reorder %s/%s: write rank %d: %w", provider, id, i+1, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("reorder %s/%s: commit: %w", provider, id, err)
	}
	return nil
}

// CreateCombo inserts a new combo routing configuration.
func (r *Repo) CreateCombo(id, name, kind, modelsJSON, strategy string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	var kindVal any
	if kind != "" {
		kindVal = kind
	}
	_, err := r.Exec(
		`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES (?, ?, ?, ?, ?, ?)`,
		id, name, kindVal, modelsJSON, now, now,
	)
	if err != nil {
		return fmt.Errorf("create combo %s: %w", id, err)
	}
	if strategy != "" {
		// Update strategy if column exists in the schema
		_, _ = r.Exec(`UPDATE combos SET strategy = ? WHERE id = ?`, strategy, id)
	}
	return nil
}

// UpdateCombo updates an existing combo routing configuration.
func (r *Repo) UpdateCombo(id, name, kind, modelsJSON, strategy string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	var kindVal any
	if kind != "" {
		kindVal = kind
	}
	_, err := r.Exec(
		`UPDATE combos SET name = ?, kind = ?, models = ?, updatedAt = ? WHERE id = ?`,
		name, kindVal, modelsJSON, now, id,
	)
	if err != nil {
		return fmt.Errorf("update combo %s: %w", id, err)
	}
	if strategy != "" {
		// Update strategy if column exists in the schema
		_, _ = r.Exec(`UPDATE combos SET strategy = ? WHERE id = ?`, strategy, id)
	}
	return nil
}

// DeleteCombo deletes a combo configuration by its ID.
func (r *Repo) DeleteCombo(id string) error {
	_, err := r.Exec(`DELETE FROM combos WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete combo %s: %w", id, err)
	}
	return nil
}

// GetApiKeys retrieves all client API keys ordered by createdAt DESC.
//
// The read goes through the shared apiKeyColumns/apiKeyScan pair so a new
// governance column is added in exactly one place; a hand-copied SELECT here
// is how a column silently stops being returned to the dashboard.
func (r *Repo) GetApiKeys() ([]*models.APIKey, error) {
	rows, err := r.QueryContext(context.Background(), r.apiKeyColumnsFor()+` FROM apiKeys ORDER BY createdAt DESC`)
	if err != nil {
		return nil, fmt.Errorf("get api keys: %w", err)
	}
	defer rows.Close()

	withBudget := r.budgetColumnsPresent()
	keys := make([]*models.APIKey, 0)
	for rows.Next() {
		var k models.APIKey
		dest, apply := apiKeyScan(&k, withBudget)
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		apply()
		keys = append(keys, &k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate api keys: %w", err)
	}
	return keys, nil
}

// CreateApiKey inserts a new client API key with isActive set to 1.
func (r *Repo) CreateApiKey(id, key, name, machineID string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	var nameVal, machineVal any
	if name != "" {
		nameVal = name
	}
	if machineID != "" {
		machineVal = machineID
	}
	_, err := r.Exec(
		`INSERT INTO apiKeys (id, key, name, machineId, isActive, createdAt) VALUES (?, ?, ?, ?, 1, ?)`,
		id, key, nameVal, machineVal, now,
	)
	if err != nil {
		return fmt.Errorf("create api key %s: %w", id, err)
	}
	return nil
}

// DeleteApiKey deletes a client API key by its ID.
func (r *Repo) DeleteApiKey(id string) error {
	_, err := r.Exec(`DELETE FROM apiKeys WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete api key %s: %w", id, err)
	}
	return nil
}

// SetApiKeyStatus updates the isActive status of a client API key.
func (r *Repo) SetApiKeyStatus(id string, isActive bool) error {
	activeInt := 0
	if isActive {
		activeInt = 1
	}
	_, err := r.Exec(`UPDATE apiKeys SET isActive = ? WHERE id = ?`, activeInt, id)
	if err != nil {
		return fmt.Errorf("set api key status %s: %w", id, err)
	}
	return nil
}

// UpdateApiKeyUsage increments usedCount and sets lastUsedAt.
func (r *Repo) UpdateApiKeyUsage(keyID string) error {
	return r.AddApiKeyUsage(keyID, 1, time.Now().UTC())
}

// AddApiKeyUsage adds count to usedCount and sets lastUsedAt in one
// statement. It is the flush form of UpdateApiKeyUsage: the auth
// middleware accumulates per-key counts in memory (middleware's
// apikey_usage.go) and lands them batched, so a burst of requests
// through one key costs one UPDATE per flush instead of one UPDATE —
// and one row lock — per request (review F1).
func (r *Repo) AddApiKeyUsage(keyID string, count int, lastUsed time.Time) error {
	if count <= 0 {
		return nil
	}
	_, err := r.Exec(
		`UPDATE apiKeys SET lastUsedAt = ?, usedCount = usedCount + ? WHERE id = ?`,
		lastUsed.UTC().Format(time.RFC3339), count, keyID,
	)
	if err != nil {
		return fmt.Errorf("update api key usage %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyRateLimit updates rate limit columns for an API key.
func (r *Repo) SetApiKeyRateLimit(keyID string, rpm, tpm, concurrency int) error {
	_, err := r.Exec(
		`UPDATE apiKeys SET rateLimitRPM = ?, rateLimitTPM = ?, rateLimitConcurrency = ? WHERE id = ?`,
		rpm, tpm, concurrency, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key rate limit %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyBudget updates the cumulative token quota and the concurrency-queue
// timeout for an API key (F-1b).
//
// Both are whole non-negative counts where 0 means "unset": a quota of 0 is
// unlimited and a queue timeout of 0 falls back to the server default, exactly
// as the dashboard's own columns read them.
func (r *Repo) SetApiKeyBudget(keyID string, tokenQuota, queueTimeoutMs int) error {
	_, err := r.Exec(
		`UPDATE apiKeys SET tokenQuota = ?, queueTimeoutMs = ? WHERE id = ?`,
		tokenQuota, queueTimeoutMs, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key budget %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyPeriodBudget updates the per-period spend ceiling for an API key
// (F-2): the cost and token limits, the window they are measured over, the
// alert percentage and whether the ceiling refuses with 402 when reached.
//
// 0 and "" mean "not set" on every column, which leaves the key's plan (or no
// budget) in charge — the same convention rateLimitRPM uses, so a dashboard
// dialog that blanks a field disables that axis rather than setting it to zero.
func (r *Repo) SetApiKeyPeriodBudget(keyID string, limitMicros, limitTokens int64, period string, alertPct int, hardCutoff bool) error {
	_, err := r.ExecContext(context.Background(),
		`UPDATE apiKeys SET limitMicros = ?, limitTokens = ?, budgetPeriod = ?, alertPct = ?, hardCutoff = ? WHERE id = ?`,
		limitMicros, limitTokens, period, alertPct, boolToInt(hardCutoff), keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key period budget %s: %w", keyID, err)
	}
	return nil
}

// GetApiKeyTokenUsage returns the cumulative prompt+completion tokens a key has
// spent since its budget was last reset, which is what tokenQuota is measured
// against. A key that has never been reset spends against its whole life, the
// pre-#365 answer; see ResetApiKeyQuota for why the reset is a baseline stamp
// rather than a counter.
//
// Matching is by the raw key's masked form, because that is what this gateway
// writes into usageHistory (maskAPIKey). The stored value is not uniform across
// a shared database: rows the upstream Next.js dashboard wrote keep the full
// key, so both spellings are matched. A missing or empty history is 0 tokens
// spent, not an error — a fresh key has simply spent nothing.
func (r *Repo) GetApiKeyTokenUsage(rawKey string) (int, error) {
	// The limiter's reader interface predates context, and this method is the
	// one it calls, so the lookup runs on the background context rather than
	// widening a shipped interface from under the middleware package.
	ctx := context.Background()
	mark, err := r.quotaResetIDForKey(ctx, rawKey)
	if err != nil {
		return 0, err
	}
	return r.tokenUsageSince(ctx, rawKey, mark)
}

// SetApiKeyExpiry sets expiresAt for an API key.
func (r *Repo) SetApiKeyExpiry(keyID, expiresAt string) error {
	_, err := r.Exec(
		`UPDATE apiKeys SET expiresAt = ? WHERE id = ?`,
		expiresAt, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key expiry %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyMetadata sets metadata JSON for an API key.
func (r *Repo) SetApiKeyMetadata(keyID, metadata string) error {
	_, err := r.Exec(
		`UPDATE apiKeys SET metadata = ? WHERE id = ?`,
		metadata, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key metadata %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyName renames an API key. The name is operator-facing only — it never
// reaches the wire — so an empty value clears it and the UI falls back to the
// masked display.
func (r *Repo) SetApiKeyName(keyID, name string) error {
	_, err := r.Exec(
		`UPDATE apiKeys SET name = ? WHERE id = ?`,
		name, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key name %s: %w", keyID, err)
	}
	return nil
}

// GetKVScope retrieves all key-value pairs for a given scope.
func (r *Repo) GetKVScope(scope string) (map[string]string, error) {
	rows, err := r.Query(`SELECT key, value FROM kv WHERE scope = ?`, scope)
	if err != nil {
		return nil, fmt.Errorf("get kv scope %s: %w", scope, err)
	}
	defer rows.Close()

	result := make(map[string]string)
	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			return nil, fmt.Errorf("scan kv scope %s: %w", scope, err)
		}
		result[key] = val
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate kv scope %s: %w", scope, err)
	}
	return result, nil
}

// SetKV inserts or updates a key-value pair for a given scope.
func (r *Repo) SetKV(scope, key, value string) error {
	_, err := r.Exec(
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?) ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
		scope, key, value,
	)
	if err != nil {
		return fmt.Errorf("set kv [%s] %s: %w", scope, key, err)
	}
	return nil
}

// KVEntry is one key-value pair written by SetKVMany.
type KVEntry struct {
	Key   string
	Value string
}

// SetKVMany writes every entry of one scope in a single transaction.
//
// The bulk custom-model save is one request by design
// (docs/provider-limits-plan.md D9), and a response that reports "8 added" must
// not leave three of them written because the process stopped halfway: either the
// batch lands or none of it does. The per-line reasons in that response explain
// the lines the caller dropped before the write, which is where a genuinely
// rejected line belongs — not in a half-applied table.
func (r *Repo) SetKVMany(ctx context.Context, scope string, entries []KVEntry) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set kv batch [%s]: %w", scope, err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, entry := range entries {
		if _, err := tx.ExecContext(ctx,
			r.Rebind(`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?) ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`),
			scope, entry.Key, entry.Value,
		); err != nil {
			return fmt.Errorf("set kv batch [%s] %s: %w", scope, entry.Key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set kv batch [%s]: %w", scope, err)
	}
	return nil
}

// DeleteKV removes a key-value pair for a given scope.
func (r *Repo) DeleteKV(scope, key string) error {
	_, err := r.Exec(`DELETE FROM kv WHERE scope = ? AND key = ?`, scope, key)
	if err != nil {
		return fmt.Errorf("delete kv [%s] %s: %w", scope, key, err)
	}
	return nil
}

// GetSettingsRaw reads settings row id=1 data JSON into map[string]any.
// Returns an empty map if no settings row exists.
func (r *Repo) GetSettingsRaw() (map[string]any, error) {
	return r.getSettingsRaw(false)
}

// getSettingsRaw is GetSettingsRaw with the read's freshness as a
// choice: the settings row comes through the shared TTL cache (see
// settings.go), except when force is set — the read-modify-write in
// updateSettings must merge into the row as it is, never into a copy
// up to a TTL old.
func (r *Repo) getSettingsRaw(force bool) (map[string]any, error) {
	var rawData string
	var found bool
	var err error
	if force {
		rawData, found, err = r.fetchSettingsRow()
	} else {
		rawData, found, err = r.readSettingsRow()
	}
	if err != nil {
		return nil, fmt.Errorf("get settings raw: %w", err)
	}
	if !found || rawData == "" {
		return make(map[string]any), nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawData), &raw); err != nil {
		return nil, fmt.Errorf("unmarshal settings data: %w", err)
	}
	if raw == nil {
		raw = make(map[string]any)
	}
	return raw, nil
}

// UpdateSettingsRaw reads settings row id=1 data JSON into map[string]any,
// merges updates into it, re-marshals, and updates settings row id=1.
//
// The merge runs under the settings write lock, and a row that cannot be read
// is not replaced: writing back only the updates would drop every other
// setting the operator had set.
func (r *Repo) UpdateSettingsRaw(updates map[string]any) error {
	return r.updateSettings(func(existing map[string]any) error {
		for k, v := range updates {
			existing[k] = v
		}
		return nil
	})
}
