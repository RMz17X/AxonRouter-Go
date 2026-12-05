package dashboard

import (
	"errors"
	"testing"

	"axonrouter/proxy/internal/db"
	"axonrouter/proxy/internal/db/dbtest"
)

// The MiniMax Code device flow hands out an opaque `mmoat_…` token, not a
// JWT, so there is no `sub` claim to key the connection identity off. Before
// the fix the OAuth create path therefore had NO identity at all: every
// re-push of the same account inserted a second row and answered HTTP 200,
// so the farm grew hundreds of duplicate connections — and the router then
// burned the same account's quota twice.
//
// These tests run against a real PostgreSQL (internal/db/dbtest provisions a
// throwaway schema inside the database INTEGRATION_DATABASE_URL names). When
// no database is configured the suite skips.
func pgConnRepo(t *testing.T) *db.Repo {
	t.Helper()
	conn, _, cleanupDB, err := dbtest.NewSchemaHandle("minimaxdup")
	if err != nil {
		if errors.Is(err, dbtest.ErrNoDatabase) {
			t.Skipf("skipping database-backed test: %v", err)
		}
		t.Fatalf("provision test database: %v", err)
	}
	t.Cleanup(cleanupDB)
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	return db.NewRepo(conn)
}

// TestFindDuplicateConnection_MiniMaxCode pins the identity rule that stops
// the duplicates.
func TestFindDuplicateConnection_MiniMaxCode(t *testing.T) {
	repo := pgConnRepo(t)
	h := &DashboardHandler{Repo: repo}

	existingID := "minimax-dup-existing"
	existingData := `{"apiKey":"mmoat_firsttoken","providerSpecificData":{"authMethod":"device"}}`
	if err := repo.CreateProviderConnectionFull(existingID, "minimax-code-global", "oauth", "user@example.com", nil, existingData); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	t.Run("the same account is recognised as a duplicate", func(t *testing.T) {
		incoming := map[string]any{
			"apiKey":               "mmoat_secondtoken",
			"providerSpecificData": map[string]any{"authMethod": "device"},
		}
		dup, _ := h.findDuplicateConnection("minimax-code-global", incoming, "user@example.com")
		if dup == nil {
			t.Fatal("the same account must be recognised as a duplicate")
		}
		if dup.ID != existingID {
			t.Errorf("duplicate id = %q, want %q", dup.ID, existingID)
		}
	})

	t.Run("a different account is not a duplicate", func(t *testing.T) {
		incoming := map[string]any{
			"apiKey":               "mmoat_other",
			"providerSpecificData": map[string]any{"authMethod": "device"},
		}
		dup, _ := h.findDuplicateConnection("minimax-code-global", incoming, "other@example.com")
		if dup != nil {
			t.Errorf("a different account must not be a duplicate, got %+v", dup)
		}
	})

	t.Run("the credential email matches even under another label", func(t *testing.T) {
		incoming := map[string]any{
			"apiKey":               "mmoat_third",
			"email":                "user@example.com",
			"providerSpecificData": map[string]any{"authMethod": "device"},
		}
		dup, _ := h.findDuplicateConnection("minimax-code-global", incoming, "Key 1")
		if dup == nil {
			t.Fatal("the credential email must be recognised as the identity")
		}
	})
}

// TestIdentityOf_MiniMaxCode pins the identity rule itself.
func TestIdentityOf_MiniMaxCode(t *testing.T) {
	t.Run("the label is the account mailbox", func(t *testing.T) {
		got := IdentityOf("minimax-code-global", map[string]any{}, "User@Example.com")
		if got.Kind != "email" || got.Value != "user@example.com" {
			t.Errorf("identity = %+v, want email/user@example.com", got)
		}
	})

	t.Run("the credential email wins over the label", func(t *testing.T) {
		got := IdentityOf("minimax-code-global", map[string]any{"email": "acct@example.com"}, "Key 1")
		if got.Kind != "email" || got.Value != "acct@example.com" {
			t.Errorf("identity = %+v, want email/acct@example.com", got)
		}
	})

	t.Run("a label that is not a mailbox is no identity", func(t *testing.T) {
		got := IdentityOf("minimax-code-global", map[string]any{}, "Key 1")
		if got.Kind != "" {
			t.Errorf("identity = %+v, want empty", got)
		}
	})

	t.Run("the aliases resolve to the same rule", func(t *testing.T) {
		for _, alias := range []string{"minimax-code", "mmg", "mmc"} {
			got := IdentityOf(alias, map[string]any{}, "user@example.com")
			if got.Kind != "email" {
				t.Errorf("%s identity = %+v, want email", alias, got)
			}
		}
	})

	t.Run("other providers keep their own rules", func(t *testing.T) {
		// A plain apikey provider has no identity and must stay untouched.
		if got := IdentityOf("deepseek", map[string]any{}, "Key 1"); got.Kind != "" {
			t.Errorf("deepseek identity = %+v, want empty", got)
		}
		// GitHub keeps using its numeric user id.
		got := IdentityOf("github", map[string]any{
			"providerSpecificData": map[string]any{"githubUserId": "12345"},
		}, "alice")
		if got.Kind != "githubUserId" || got.Value != "12345" {
			t.Errorf("github identity = %+v, want githubUserId/12345", got)
		}
	})
}
