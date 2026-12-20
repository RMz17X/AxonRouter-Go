package db

import (
	"context"
	"fmt"
	"strings"

	"axonrouter/proxy/internal/models"
)

// ClientUsagePageFilter carries one /api/providers/client list request
// (the quota tracker's data source). Every filter the handler used to
// apply in memory over a full-table load is expressed here in SQL, so
// a page fetch reads the counts and the page slice only — searching
// for an account on page 40 no longer depends on what is loaded.
type ClientUsagePageFilter struct {
	Provider      string   // "" = all providers
	AccountStatus string   // "all" | "active" | "inactive"
	Search        string   // raw search text; "" = no search filter
	Supported     []string // usage-supported providers (the eligibility list)
	APIKey        []string // providers also eligible with an API key
	Sort          string   // "" | "priority" | "provider" | "credit-desc" | "remaining-desc" | "remaining-asc"
	Page          int
	PageSize      int
}

// SortCreditDesc is the sort mode that ranks MiniMax Code accounts by
// their stored credits balance, richest first. It is honoured only for
// the two MiniMax Code providers (see creditDescOrder); every other
// provider keeps the established provider/priority order.
const SortCreditDesc = "credit-desc"

// SortRemainingDesc ranks accounts by their binding quota window — the
// smallest remaining percentage across the account's stored quota rows —
// most remaining first.
const SortRemainingDesc = "remaining-desc"

// SortRemainingAsc ranks accounts by the same binding quota window, least
// remaining first.
const SortRemainingAsc = "remaining-asc"

// creditSortProviders are the providers whose quota rows carry a stored
// credits balance. The sort is meaningless for every other provider, so
// the mode is ignored there rather than half-applied.
var creditSortProviders = map[string]bool{
	"minimax-code":        true,
	"minimax-code-global": true,
}

// CreditSortProvider reports whether the credit-desc sort mode applies
// to a provider. The handler asks before it puts the mode in the
// filter, so a caller that asks for the mode on any other provider
// keeps the established order.
func CreditSortProvider(provider string) bool {
	return creditSortProviders[provider]
}

// ClientUsagePage is one filtered page plus the counts at each filter
// level, matching the response the handler has always produced.
type ClientUsagePage struct {
	Connections           []*models.ProviderConnection
	Total                 int // after every filter, search included
	EligibleTotal         int // eligibility only
	ProviderFilteredTotal int // eligibility + provider
	ProviderOptions       []string
	Page                  int // the clamped page actually served
	TotalPages            int
}

// FatalDisableErrorSignatures are the stored-error substrings that mark
// an account as fatally disabled. The dashboard's auto-disable sweep
// (isFatalAccountDisableError) matches on this same list; the SQL
// pre-filter in GetFatalDisableCandidates must stay a superset of the
// Go check, which re-verifies every candidate exactly.
var FatalDisableErrorSignatures = []string{
	"disabled in this account",
	"terms of service",
	"tos_violation",
	"account disabled",
	"validation_required",
	"verify your account",
	"email_verification_required",
	"verify your email address",
	"invalid_grant",
	"token refresh rejected",
}

// inClause appends one ? placeholder per value and returns the column's
// IN (...) predicate.
func providerInClause(column string, values []string, args *[]any) string {
	ph := make([]string, len(values))
	for i, v := range values {
		ph[i] = "?"
		*args = append(*args, v)
	}
	return column + " IN (" + strings.Join(ph, ",") + ")"
}

// clientUsageWhere builds the WHERE clause for one filter level:
// 0 = eligibility, 1 = + provider, 2 = + account status and search.
// The predicates translate the handler's previous in-memory filters
// one for one:
//   - eligibility: provider is usage-supported AND (oauth OR an
//     api-key provider) — isUsageEligibleConnection.
//   - account status: IsEffectivelyActive(isActive, "", cooldown)
//     reduces, for an empty testStatus and lastError, to isActive = 1
//     with no live modelLock_* entry in data. A lock is live only while
//     its stored RFC3339 timestamp is in the future — matching
//     providers.HasActiveCooldown — so expired markers no longer keep
//     a recovered account in the inactive bucket.
//   - search: literal substring (LIKE-escaped) over the identity
//     fields the page displays, mirroring upstream's SQL search set.
func clientUsageWhere(f ClientUsagePageFilter, level int) (string, []any) {
	var clauses []string
	var args []any
	// The OAuth predicate stays literal SQL because it runs in the database:
	// applying the Go normalizer per row would mean pulling the page into
	// memory and filtering there. The list is the oauth kind's stored
	// spellings — the set providers.NormalizeAuthType maps onto the oauth
	// kind — so a legacy row written as "access_token" still matches.
	clauses = append(clauses, "("+providerInClause("provider", f.Supported, &args)+
		" AND (LOWER(authType) IN ('oauth','oauth2','access_token','accesstoken','refresh_token','token_oauth') OR "+
		providerInClause("provider", f.APIKey, &args)+"))")
	if level >= 1 && f.Provider != "" {
		clauses = append(clauses, "provider = ?")
		args = append(args, f.Provider)
	}
	if level >= 2 {
		// "Active" means the row is enabled: isActive = 1. A live modelLock
		// used to exclude a row from the active bucket too — but a lock is
		// per-MODEL state (one spent M Plan window or one parked model), not
		// account liveness, and on a provider whose accounts rotate through
		// model locks the quota tracker then hid thousands of enabled,
		// payable accounts from both the list and the search. The lock still
		// shows on the row as its own countdown badge.
		active := "(isActive = 1)"
		switch f.AccountStatus {
		case "active":
			clauses = append(clauses, active)
		case "inactive":
			clauses = append(clauses, "NOT "+active)
		}
		if strings.TrimSpace(f.Search) != "" {
			clauses = append(clauses, clientUsageSearchClause(&args, f.Search))
		}
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// clientUsageSearchClause matches the search text as a literal,
// case-insensitive substring across the account identity fields:
// name, email, connection id, provider, and the display identity
// stored in data (displayName, username, githubLogin) — the label the
// page renders is name, then email, then displayName, so all three
// must be findable.
func clientUsageSearchClause(args *[]any, search string) string {
	pattern := "%" + escapeLikePattern(strings.TrimSpace(search)) + "%"
	fields := []string{
		"name", "email", "id", "provider",
		"data->>'displayName'", "data->>'username'", "data->>'githubLogin'",
	}
	parts := make([]string, len(fields))
	for i, field := range fields {
		parts[i] = field + " ILIKE ? ESCAPE '\\'"
		*args = append(*args, pattern)
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

// escapeLikePattern quotes the LIKE wildcards so the search text keeps
// the literal-substring semantics the previous in-memory matcher had.
func escapeLikePattern(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "%", "\\%")
	s = strings.ReplaceAll(s, "_", "\\_")
	return s
}

// providerOrderCase renders the ORDER BY rank expression that groups
// providers in eligibility-list order, replicating
// sortProviderConnections: list order first (unlisted last), then
// provider name, then priority (nil = 0), then name. The trailing id
// tiebreak keeps page boundaries stable for exact ties, which the
// stable in-memory sort got from the underlying row order.
func providerOrderCase(providers []string, args *[]any) string {
	var sb strings.Builder
	sb.WriteString("CASE provider")
	for i, p := range providers {
		fmt.Fprintf(&sb, " WHEN ? THEN %d", i)
		*args = append(*args, p)
	}
	fmt.Fprintf(&sb, " ELSE %d END", len(providers))
	return sb.String()
}

// qualifiedProviderConnectionColumns is providerConnectionColumns with
// every column bound to providerConnections. It is what the credit sort
// path selects: the join to minimaxClaimState adds a second table that
// carries its own updatedAt, and an unqualified column list would be
// ambiguous.
func qualifiedProviderConnectionColumns() string {
	parts := strings.Split(providerConnectionColumns, ", ")
	for i, p := range parts {
		parts[i] = "providerConnections." + p
	}
	return strings.Join(parts, ", ")
}

// creditDescOrder renders the ORDER BY fragment that ranks accounts by
// their stored credits balance, richest first.
//
// The balance lives in two places, and the split is why the order was
// wrong for almost every account:
//
//   - minimaxBalanceState is the snapshot the auto-claim sweep refreshes
//     for every active MiniMax account, and the table the video lane
//     ranks by. It is populated for the whole fleet.
//   - minimaxClaimState.creditBalance is the ledger column the quota
//     page reads. It was written only by a dashboard quota read, so it
//     was NULL for every account nobody had opened the quota page for.
//
// Both are keyed by connection id — one row per connection, not per
// provider — so the joins are plain LEFT JOINs on the connection id. The
// LEFT JOIN is what keeps every account in the page: an account with
// neither row must not be dropped from the list.
//
// The snapshot join projects only the two columns it is joined for.
// minimaxBalanceState carries a provider column of its own, and joining
// the table whole makes the statement's unqualified provider reference
// (the provider filter, the search clause) ambiguous between the two
// tables — the database rejects that with "column reference provider is
// ambiguous". The projection keeps the second table from carrying a
// competing column into the statement's namespace.
//
// NULLS LAST is the ordering rule that matters: an unknown balance is
// not a zero balance. A never-read account sorts after every account
// with a known balance, rather than tying with the genuinely broke ones
// at the bottom.
//
// The fragment is applied before the provider/priority order, so it
// decides the page's membership; the established order stays as the
// tiebreak among equal balances, which keeps the page boundaries
// stable.
func creditDescOrder(provider string) string {
	if provider == "" || !creditSortProviders[provider] {
		return ""
	}
	return " LEFT JOIN minimaxClaimState mcs ON mcs.connectionId = providerConnections.id" +
		" LEFT JOIN (SELECT connectionId, balance FROM minimaxBalanceState) mbs" +
		" ON mbs.connectionId = providerConnections.id"
}

// creditDescOrderBy is the ordering expression paired with the joins
// above.
//
// The snapshot is read first: it is the store the sweep keeps fresh for
// every account, so it is the one that knows the balance of an account
// nobody opened the quota page for. The ledger column is the fallback
// for an account the sweep has not reached, so a balance read from the
// dashboard still counts.
//
// COALESCE is what makes the two stores one number: an account with a
// snapshot uses the snapshot's amount, an account with only a ledger
// value uses that, and an account with neither stays NULL — which
// NULLS LAST puts after every known balance.
const creditDescOrderBy = "COALESCE(mbs.balance, mcs.creditBalance) DESC NULLS LAST"

func (r *Repo) countClientUsage(ctx context.Context, f ClientUsagePageFilter, level int) (int, error) {
	where, args := clientUsageWhere(f, level)
	var n int
	err := r.QueryRowContext(ctx, "SELECT COUNT(*) FROM providerConnections"+where, args...).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("Repo.countClientUsage: %w", err)
	}
	return n, nil
}

// GetClientUsagePage serves one /api/providers/client page entirely
// from SQL: three counts (eligibility, + provider, + status/search),
// the provider option list when unfiltered, and the page slice in the
// handler's established order.
func (r *Repo) GetClientUsagePage(ctx context.Context, f ClientUsagePageFilter) (*ClientUsagePage, error) {
	out := &ClientUsagePage{}
	var err error
	if out.EligibleTotal, err = r.countClientUsage(ctx, f, 0); err != nil {
		return nil, err
	}
	if out.ProviderFilteredTotal, err = r.countClientUsage(ctx, f, 1); err != nil {
		return nil, err
	}
	if out.Total, err = r.countClientUsage(ctx, f, 2); err != nil {
		return nil, err
	}

	if f.Provider == "" {
		out.ProviderOptions = []string{}
		where, args := clientUsageWhere(f, 0)
		rows, err := r.QueryContext(ctx, "SELECT DISTINCT provider FROM providerConnections"+where+" ORDER BY provider", args...)
		if err != nil {
			return nil, fmt.Errorf("Repo.GetClientUsagePage options: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err == nil {
				out.ProviderOptions = append(out.ProviderOptions, p)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("Repo.GetClientUsagePage options: %w", err)
		}
	}

	out.TotalPages = 1
	if out.Total > 0 {
		out.TotalPages = (out.Total + f.PageSize - 1) / f.PageSize
	}
	out.Page = f.Page
	if out.Page > out.TotalPages {
		out.Page = out.TotalPages
	}
	offset := (out.Page - 1) * f.PageSize

	where, args := clientUsageWhere(f, 2)
	order := providerOrderCase(f.Supported, &args)
	// The credit sort is a join plus one ordering expression ahead of the
	// established provider/priority order, and only for the two MiniMax
	// Code providers. Every other provider and every other sort mode
	// renders the same statement as before, byte for byte.
	join := ""
	orderBy := order
	columns := providerConnectionColumns
	switch f.Sort {
	case SortCreditDesc:
		if j := creditDescOrder(f.Provider); j != "" {
			join = j
			orderBy = creditDescOrderBy + ", " + order
			// The join adds a second table to the statement, and both
			// tables carry an updatedAt column. The column list is
			// qualified for this path so the statement stays
			// unambiguous; without the join the bare list is unchanged.
			columns = qualifiedProviderConnectionColumns()
		}
	case SortRemainingDesc, SortRemainingAsc:
		// The remaining sort ranks every provider by the binding quota
		// window stored in the snapshot table. The join is a LEFT JOIN, so
		// an account whose quota was never read stays in the list — as the
		// last one, because an unknown remaining amount is not a zero one.
		join = quotaSnapshotOrderJoin
		orderBy = quotaSnapshotOrderBy(f.Sort) + ", " + order
		columns = qualifiedProviderConnectionColumns()
	}
	query := "SELECT " + columns + " FROM providerConnections" + join + where +
		" ORDER BY " + orderBy + ", provider, COALESCE(priority, 0), COALESCE(name, ''), id LIMIT ? OFFSET ?"
	args = append(args, f.PageSize, offset)
	conns, err := r.listProviderConnectionsContext(ctx, query, args)
	if err != nil {
		return nil, fmt.Errorf("Repo.GetClientUsagePage rows: %w", err)
	}
	out.Connections = conns
	return out, nil
}

// GetFatalDisableCandidates returns the still-active connections whose
// stored lastError carries a fatal-disable signature — the only rows
// the dashboard's auto-disable sweep can act on. The SQL match is a
// pre-filter (data->>'lastError' flattens both stored shapes into
// text); the sweep re-checks each row with the exact Go predicate.
func (r *Repo) GetFatalDisableCandidates(ctx context.Context) ([]*models.ProviderConnection, error) {
	parts := make([]string, len(FatalDisableErrorSignatures))
	args := make([]any, len(FatalDisableErrorSignatures))
	for i, sig := range FatalDisableErrorSignatures {
		parts[i] = "strpos(lower(COALESCE(data->>'lastError', '')), ?) > 0"
		args[i] = sig
	}
	query := "SELECT " + providerConnectionColumns + " FROM providerConnections WHERE isActive = 1 AND (" +
		strings.Join(parts, " OR ") + ")"
	conns, err := r.listProviderConnectionsContext(ctx, query, args)
	if err != nil {
		return nil, fmt.Errorf("Repo.GetFatalDisableCandidates: %w", err)
	}
	return conns, nil
}
