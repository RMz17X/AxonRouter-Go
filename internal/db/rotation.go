package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// rotationTimestampFormat is a fixed-width RFC3339 with nanoseconds. The
// round-robin selector compares lastUsedAt as a string to stay allocation-free
// on the hot path, and that only works if the fractional part is zero-padded to
// a constant width: time.RFC3339Nano trims trailing zeros, which would make
// "…:00.5Z" sort after "…:00.500000001Z".
//
// Nanosecond width alone does not buy strict ordering, though. time.Now is a
// wall-clock read whose resolution is the platform's, not Go's promise: on the
// Windows host this was diagnosed on, back-to-back calls advanced the clock only
// every ~815µs, so a burst of rotation picks inside one millisecond all
// formatted to the same string. Rows with equal stamps are indistinguishable to
// the least-recently-used tie-break, which then keeps handing back the same
// account — the exact "round robin never reaches the next account" symptom.
// nextRotationStamp therefore pushes the value past whatever is already
// stored whenever the clock would not beat it, making ordering a property of
// the write path instead of a property of the clock.
const rotationTimestampFormat = "2006-01-02T15:04:05.000000000Z07:00"

// rotationClock is the wall clock stamps are derived from. It is a variable only
// so tests can freeze it and pin the ordering guarantee against a clock that
// never advances; production always reads time.Now.
var rotationClock = time.Now

// The stamp write is bookkeeping — the selector already falls back to an
// in-memory stamp when the write is lost — so it must never be able to stall
// the request path. Two bounds keep it that way:
//
//   - rotationStampTimeout is the deadline of the WHOLE stamp transaction
//     (connection acquisition included). It is what a request waits at most;
//     past it the stamp is abandoned and the caller keeps its in-memory
//     stamp.
//   - rotationStampLockTimeout is the server-side lock wait limit, set
//     INSIDE the transaction. It is deliberately SHORTER than the deadline
//     above, so the server cancels the waiting statement itself — the
//     transaction ends in an aborted state that a ROLLBACK cleans up, and
//     the pooled connection goes back to the pool healthy. Letting the
//     deadline fire first instead tears the connection down (pgx's default
//     context watcher kills the socket rather than asking the server to
//     cancel), which would trade a bounded wait for a pool of dead
//     connections under exactly the load that caused the outage.
//
// The two are the same order of magnitude on purpose: the brief for the
// 2026-12-18 incident asks for a bound "of the order of 250 ms", and the
// headroom between them is what the ROLLBACK and the COMMIT ride on.
const (
	rotationStampTimeout     = 250 * time.Millisecond
	rotationStampLockTimeout = "200ms"
	rotationRollbackTimeout  = 2 * time.Second
)

// TouchConnectionRotation stamps a connection as the one just selected by the
// persistent round-robin and sets its consecutive-use counter to exactly
// `consecutive` (1 for a fresh pick, previous+1 while a sticky window holds).
// It deliberately sets the counter rather than incrementing it: the selector
// decides the value from the row it read, and a lost race should converge on a
// fresh window rather than drift upward forever.
//
// The returned string is the value actually persisted, so the caller mirrors it
// onto its in-memory row instead of reading the clock a second time and getting
// a different answer.
//
// The write is bounded (see rotationStampTimeout): when the stamp cannot land
// fast, this returns an error instead of waiting, and the caller keeps the
// in-memory stamp it already computed.
func (r *Repo) TouchConnectionRotation(connectionID string, consecutive int) (string, error) {
	return r.stampConnection(context.Background(), connectionID, consecutive, false)
}

// TouchConnectionRotationContext is TouchConnectionRotation with the caller's
// context: a client that disconnected abandons the stamp immediately instead of
// holding a pooled connection for the rest of the timeout.
func (r *Repo) TouchConnectionRotationContext(ctx context.Context, connectionID string, consecutive int) (string, error) {
	return r.stampConnection(ctx, connectionID, consecutive, false)
}

// UpdateConnectionLastUsed records a successful request against a connection and
// increments its consecutive-use counter. It shares the rotation stamp source so
// a media request cannot write a stamp that sorts ahead of the chat path's.
//
// Like the rotation stamp it is bounded: a failed write is reported to the
// caller, which ignores it — the bookkeeping is best-effort.
//
// This keeps the no-context signature on purpose. The media handlers call it
// AFTER the response has been written, so the request context is often already
// cancelled by then; threading it would skip the write (and with it the
// consecutive-use counter) on exactly the requests that succeeded. The deadline
// in stampConnection is what bounds this path.
func (r *Repo) UpdateConnectionLastUsed(connectionID string) error {
	_, err := r.stampConnection(context.Background(), connectionID, 0, true)
	return err
}

// stampConnection writes a rotation stamp strictly greater than every stamp
// already stored, reading the current maximum and writing the new value under a
// single write lock.
//
// The lock is taken up front: an explicit table lock inside a plain
// BEGIN (PostgreSQL has no BEGIN IMMEDIATE form; the SHARE UPDATE EXCLUSIVE
// table lock conflicts with itself, so it serializes stamp writers against
// each other for the transaction's duration, while leaving ordinary row
// writers alone). A deferred transaction would only acquire it at the UPDATE —
// after MAX had been read — so two processes sharing one database could both
// read the same maximum and mint the same stamp for two different rows,
// reintroducing the tie the selector cannot break. Under this the guarantee
// also survives a restart, because the stamps live in the rows and not in
// process memory.
//
// The lock mode is SHARE UPDATE EXCLUSIVE, not EXCLUSIVE. The old EXCLUSIVE
// lock conflicted with the row-exclusive lock every other UPDATE takes, so a
// stamp writer blocked EVERY writer of the table — and the stamp writer itself
// queued behind whoever held it. SHARE UPDATE EXCLUSIVE keeps the guarantee
// this lock exists for (stamp writers exclude each other, so the MAX read and
// the UPDATE stay atomic) while no longer blocking ordinary row writers,
// which is what turned one stuck stamp into a gateway-wide outage on
// 2026-12-18.
//
// The whole transaction is bounded by rotationStampTimeout, and the server-side
// lock wait by rotationStampLockTimeout. On any failure the transaction is
// rolled back and the error returned: the stamp is bookkeeping, and the caller
// has an in-memory fallback for it.
func (r *Repo) stampConnection(parent context.Context, connectionID string, consecutive int, increment bool) (string, error) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, rotationStampTimeout)
	defer cancel()

	conn, err := r.db.Conn(ctx)
	if err != nil {
		return "", fmt.Errorf("stamp connection %s: acquire connection: %w", connectionID, err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		return "", fmt.Errorf("stamp connection %s: begin: %w", connectionID, err)
	}
	committed := false
	defer func() {
		if !committed {
			// The rollback runs on its own context: the stamp context is
			// already expired by the time it matters, and a rollback that
			// never reaches the server would leave the pooled connection
			// stuck inside an open transaction.
			rollbackCtx, rollbackCancel := context.WithTimeout(context.Background(), rotationRollbackTimeout)
			defer rollbackCancel()
			_, _ = conn.ExecContext(rollbackCtx, "ROLLBACK")
		}
	}()

	// Bound the server-side lock wait. This has to happen INSIDE the
	// transaction, because lock_timeout is a transaction-local setting: set
	// outside, it would leak into whatever the pooled connection does next.
	// With it in place the server cancels the waiting statement itself, so the
	// transaction ends aborted and the ROLLBACK above returns the connection
	// to the pool healthy.
	if _, err := conn.ExecContext(ctx, "SET LOCAL lock_timeout = '"+rotationStampLockTimeout+"'"); err != nil {
		return "", fmt.Errorf("stamp connection %s: set lock timeout: %w", connectionID, err)
	}

	if _, err := conn.ExecContext(ctx, "LOCK TABLE providerConnections IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		return "", fmt.Errorf("stamp connection %s: lock: %w", connectionID, err)
	}

	var previous sql.NullString
	if err := conn.QueryRowContext(ctx, r.Rebind(`SELECT MAX(lastUsedAt) FROM providerConnections`)).Scan(&previous); err != nil {
		return "", fmt.Errorf("stamp connection %s: read stored stamp: %w", connectionID, err)
	}
	stamp := nextRotationStamp(previous.String)

	// MAX is taken over the whole table rather than one provider pool: the
	// selector only ever compares rows of a single pool, so a table-wide
	// maximum is a stricter bound than it needs and needs no extra argument
	// threaded through to keep it that way.
	//
	// The whole-table MAX costs nothing: idx_pc_last_used_at indexes
	// lastUsedAt DESC NULLS LAST, so the aggregate is an index-only scan that
	// reads one index entry rather than the table. That is why this change
	// needs no schema migration — the index the cheaper mechanism asks for is
	// already there.
	//
	// The UPDATE RETURNS the counter it landed. In increment mode that
	// value is computed from the ROW (COALESCE + 1), so under the table
	// lock it is the authoritative count even when another process
	// stamped the same connection a moment earlier — the snapshot patch
	// below must mirror this value, not recompute one from its own
	// possibly stale copy (review cycle 2, N7). In set mode the result
	// is the literal just written. Either way a matched row guarantees a
	// non-NULL count: set mode writes a literal, increment mode
	// coalesces.
	query := `UPDATE providerConnections SET lastUsedAt = ?, consecutiveUseCount = ? WHERE id = ? RETURNING consecutiveUseCount`
	args := []any{stamp, consecutive, connectionID}
	if increment {
		query = `UPDATE providerConnections SET lastUsedAt = ?, consecutiveUseCount = COALESCE(consecutiveUseCount, 0) + 1 WHERE id = ? RETURNING consecutiveUseCount`
		args = []any{stamp, connectionID}
	}
	var newCount sql.NullInt64
	scanErr := conn.QueryRowContext(ctx, r.Rebind(query), args...).Scan(&newCount)
	stamped := true
	switch {
	case errors.Is(scanErr, sql.ErrNoRows):
		// The connection was deleted between selection and stamping:
		// nothing landed, and there is no row — or snapshot entry that
		// matters — left to order. Commit the empty transaction and
		// report the stamp as the pre-RETURNING code did.
		stamped = false
	case scanErr != nil:
		return "", fmt.Errorf("stamp connection %s: write stamp: %w", connectionID, scanErr)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return "", fmt.Errorf("stamp connection %s: commit: %w", connectionID, err)
	}
	committed = true

	// Keep any GetProviderConnections snapshot's ordering as fresh as
	// the row just written (see providerConnsTTL): the selector's
	// round-robin compares the stamps on its in-memory rows.
	if stamped && newCount.Valid {
		r.patchCachedConnectionStamp(connectionID, stamp, int(newCount.Int64))
	}

	return stamp, nil
}

// nextRotationStamp mints the stamp for one pick. The selector compares stamps
// as plain strings, so the only rule that matters is that the returned string
// sorts strictly after `previous` — which the wall clock alone does not
// guarantee, since its resolution is the platform's.
func nextRotationStamp(previous string) string {
	now := rotationClock().UTC().Format(rotationTimestampFormat)
	if previous == "" || now > previous {
		return now
	}
	prev, ok := parseRotationStamp(previous)
	if !ok {
		return now
	}
	// One nanosecond on is enough for fixed-width stamps, but not across the
	// legacy format: "…:00Z" sorts *after* "…:00.000000001Z" because '.'
	// (0x2E) beats 'Z' (0x5A), so a nanosecond bump in the same second would
	// still look older than the row it was minted to overtake. Advancing a
	// whole second puts the padded value first, which is the correct order.
	if successor := prev.Add(time.Nanosecond).Format(rotationTimestampFormat); successor > previous {
		return successor
	}
	return prev.Truncate(time.Second).Add(time.Second).Format(rotationTimestampFormat)
}

// parseRotationStamp reads back a stamp written by any version of this package:
// the fixed-width rotation format, or the plain second-precision RFC3339 that
// older rows still carry. Rows left behind by an older build must keep ordering
// correctly, otherwise one stale stamp would pin the rotation to a single row.
func parseRotationStamp(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{rotationTimestampFormat, time.RFC3339} {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// NextRotationStamp mints a stamp without touching a database, for a caller that
// only wants the formatting and tie-breaking guarantee.
func NextRotationStamp(previous string) string {
	return nextRotationStamp(previous)
}
