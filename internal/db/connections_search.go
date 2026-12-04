package db

import (
	"fmt"
	"strings"

	"axonrouter/proxy/internal/models"
)

// SearchProviderConnectionsPage answers an explicit account search straight
// from PostgreSQL: always-fresh rows (a connection the syncer inserted a
// second ago is findable immediately — the snapshot caches serve listings
// and may trail a write by their reload window, which read as "searching
// for an account that is right there"), literal case-insensitive substring
// over the same identity fields the in-memory matcher covered (name, email,
// id, provider, and the data-stored display identity), ordered by the
// shared connection sort, paginated with a total count.
//
// The identity ILIKE runs unindexed across the table — an explicit search
// paying a few hundred milliseconds over sixty thousand rows is the trade
// for never missing a row that exists.
func (r *Repo) SearchProviderConnectionsPage(provider, search string, limit, offset int) ([]*models.ProviderConnection, int, error) {
	needle := "%" + escapeLikePattern(strings.TrimSpace(search)) + "%"
	fields := []string{
		"name", "email", "id", "provider",
		"data->>'displayName'", "data->>'username'", "data->>'githubLogin'",
	}
	parts := make([]string, len(fields))
	args := make([]any, 0, len(fields)+3)
	for i, field := range fields {
		parts[i] = field + " ILIKE ? ESCAPE '\\'"
		args = append(args, needle)
	}
	where := "(" + strings.Join(parts, " OR ") + ")"
	if provider != "" {
		where += " AND provider = ?"
		args = append(args, provider)
	}

	var total int
	if err := r.QueryRow("SELECT COUNT(*) FROM providerConnections WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("search provider connections count: %w", err)
	}

	query := "SELECT " + providerConnectionColumns + " FROM providerConnections WHERE " + where +
		" " + connectionSortOrder + " LIMIT ? OFFSET ?"
	args = append(args, limit, offset)
	rows, err := r.listProviderConnections(query, args)
	if err != nil {
		return nil, 0, fmt.Errorf("search provider connections: %w", err)
	}
	return rows, total, nil
}
