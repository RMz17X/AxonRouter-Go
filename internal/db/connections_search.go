package db

import (
	"fmt"
	"strings"

	"axonrouter/proxy/internal/models"
)

// ProviderConnectionsPageFilter is one /api/connections list request that
// cannot ride the snapshot cache: an explicit search and/or a status filter
// is answered by PostgreSQL over the whole table, so a row the syncer
// inserted a second ago is found immediately (the snapshot caches may trail
// a write by their reload window, which read as "searching for an account
// that is right there") and the total the pager shows belongs to the
// filtered set rather than to the provider's entire roster.
type ProviderConnectionsPageFilter struct {
	Provider string // "" = every provider
	Search   string // raw search text; "" = no identity filter
	Status   string // "", "all", "active"/"enabled", "inactive"/"disabled"
	Limit    int
	Offset   int
}

// where renders the filter as a WHERE clause over providerConnections,
// appending its bind values in order. An empty filter yields "" so the
// caller can concatenate it unconditionally.
//
// The search is the same literal, case-insensitive substring match the
// in-memory matcher had: name, email, id, provider, and the display
// identity stored in data (displayName, username, githubLogin) — the label
// the roster renders is name, then email, then displayName, so all three
// must be findable.
//
// The status bucket is the one the quota tracker already serves: enabled
// (isActive = 1) versus not enabled. A per-model lock or a cooldown parks
// one model, not the account, so it does not move a row out of the enabled
// bucket; the row still shows its own countdown badge.
func (f ProviderConnectionsPageFilter) where(args *[]any) string {
	var clauses []string
	if provider := strings.TrimSpace(f.Provider); provider != "" {
		clauses = append(clauses, "provider = ?")
		*args = append(*args, provider)
	}
	if search := strings.TrimSpace(f.Search); search != "" {
		pattern := "%" + escapeLikePattern(search) + "%"
		fields := []string{
			"name", "email", "id", "provider",
			"data->>'displayName'", "data->>'username'", "data->>'githubLogin'",
		}
		parts := make([]string, len(fields))
		for i, field := range fields {
			parts[i] = field + " ILIKE ? ESCAPE '\\'"
			*args = append(*args, pattern)
		}
		clauses = append(clauses, "("+strings.Join(parts, " OR ")+")")
	}
	switch strings.ToLower(strings.TrimSpace(f.Status)) {
	case "active", "enabled":
		clauses = append(clauses, "(isActive = 1)")
	case "inactive", "disabled":
		clauses = append(clauses, "NOT (isActive = 1)")
	}
	if len(clauses) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(clauses, " AND ")
}

// GetProviderConnectionsPage serves one filtered page plus the count at
// that filter level. The identity ILIKE runs unindexed across the table —
// an explicit search paying a few hundred milliseconds over sixty thousand
// rows is the trade for never missing a row that exists.
func (r *Repo) GetProviderConnectionsPage(f ProviderConnectionsPageFilter) ([]*models.ProviderConnection, int, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 25
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	args := make([]any, 0, 8)
	where := f.where(&args)

	var total int
	countArgs := append([]any(nil), args...)
	if err := r.QueryRow("SELECT COUNT(*) FROM providerConnections"+where, countArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("provider connections page count: %w", err)
	}

	query := "SELECT " + providerConnectionColumns + " FROM providerConnections" + where +
		" " + connectionSortOrder + " LIMIT ? OFFSET ?"
	args = append(args, limit, offset)
	rows, err := r.listProviderConnections(query, args)
	if err != nil {
		return nil, 0, fmt.Errorf("provider connections page: %w", err)
	}
	return rows, total, nil
}

// SearchProviderConnectionsPage answers an explicit account search straight
// from PostgreSQL. Kept as the search-only entry point so callers that have
// no status filter do not have to build a ProviderConnectionsPageFilter.
func (r *Repo) SearchProviderConnectionsPage(provider, search string, limit, offset int) ([]*models.ProviderConnection, int, error) {
	return r.GetProviderConnectionsPage(ProviderConnectionsPageFilter{
		Provider: provider,
		Search:   search,
		Limit:    limit,
		Offset:   offset,
	})
}
