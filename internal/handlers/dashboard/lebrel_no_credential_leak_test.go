package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	json "encoding/json/v2"

	"axonrouter/proxy/internal/lebrel"
	"axonrouter/proxy/internal/models"
	"axonrouter/proxy/internal/providers"
)

// The secrets the lebrel rows hold.
//
// The session cookie is the credential that spends the free allowance, the
// password is what lets the gateway re-sign in, and the inference key is a
// prepaid credit. None of them may appear in any payload the dashboard
// serves — not in the connection list, not in the sanitized detail, and not
// in the stats.
const (
	lebrelTestSessionCookie = "the-session-value-do-not-leak"
	lebrelTestPassword      = "the-password-do-not-leak"
	lebrelTestAPIKey        = "leb_live_do-not-leak"
)

// lebrelSecretRow builds a lebrel account row that carries every secret the
// provider holds.
//
// The row's day is TODAY's: the allowance resets at 00:00 UTC, so a row from
// an earlier day reads as a spent allowance and the summary would report the
// rolled counters instead of the stored ones.
func lebrelSecretRow() *models.ProviderConnection {
	today := time.Now().UTC().Format("2006-01-02")
	return &models.ProviderConnection{
		ID:       lebrel.AccountRowID("a@example.com"),
		Provider: providers.LebrelID,
		AuthType: providers.AuthTypeSessions,
		IsActive: 1,
		Data: `{"providerSpecificData":{"lebrelAccounts":[{"email":"a@example.com",` +
			`"password":"` + lebrelTestPassword + `",` +
			`"apiKey":"` + lebrelTestAPIKey + `",` +
			`"cookies":{"__Secure-lebrel_identity.session_token":"` + lebrelTestSessionCookie + `"},` +
			`"turnsUsed":3,"day":"` + today + `"}]}}`,
	}
}

// No credential may reach the dashboard.
//
// The dashboard is the operator's window into the gateway, and the operator
// is the one who pasted the cookie. But the payload is also what the
// dashboard renders, what a screenshot shows, and what a browser extension
// can read — so the session cookie, the account password and the inference
// key must not be in it. The account's ADDRESS and its counters are fine:
// those are the facts the page exists to show.
func TestLebrelSanitizedConnectionCarriesNoCredential(t *testing.T) {
	row := lebrelSecretRow()

	safe := sanitizeProviderConnection(row)

	encoded, err := json.Marshal(safe)
	if err != nil {
		t.Fatalf("marshal the sanitized connection: %v", err)
	}
	payload := string(encoded)
	for _, secret := range []string{lebrelTestSessionCookie, lebrelTestPassword, lebrelTestAPIKey} {
		if strings.Contains(payload, secret) {
			t.Errorf("the sanitized connection leaks %q: %s", secret, payload)
		}
	}

	// The facts the page shows are still there.
	psd, _ := safe["providerSpecificData"].(map[string]any)
	if psd == nil {
		t.Fatalf("the sanitized connection carries no provider-specific data: %v", safe)
	}
	if got := psd["email"]; got != "a@example.com" {
		t.Errorf("the account address = %v, want the account's address", got)
	}
	if got := psd["turnsUsed"]; got != 3 {
		t.Errorf("turnsUsed = %v, want 3", got)
	}
	if got := psd["turnsLimit"]; got != lebrel.TurnsPerDay {
		t.Errorf("turnsLimit = %v, want %d", got, lebrel.TurnsPerDay)
	}
	if got := psd["resetAt"]; got == nil {
		t.Error("the account row carries no reset time")
	}
}

// The credential must not reach the provider stats either.
//
// The stats payload is a different endpoint and a different reader, and the
// leak would not be caught by the sanitized-connection case.
func TestLebrelProviderStatsCarryNoCredential(t *testing.T) {
	row := lebrelSecretRow()

	stats := computeProviderSummaryStats([]*models.ProviderConnection{row})

	encoded, err := json.Marshal(stats)
	if err != nil {
		t.Fatalf("marshal the stats: %v", err)
	}
	payload := string(encoded)
	for _, secret := range []string{lebrelTestSessionCookie, lebrelTestPassword, lebrelTestAPIKey} {
		if strings.Contains(payload, secret) {
			t.Errorf("the stats payload leaks %q: %s", secret, payload)
		}
	}
}

// The whole connections endpoint must carry no credential.
//
// The sanitized-connection test covers the sanitizer; this one covers the
// endpoint, so a second path that builds its own payload cannot slip a
// credential through.
func TestLebrelConnectionsEndpointCarriesNoCredential(t *testing.T) {
	repo, cleanup := setupLebrelImportDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	if err := repo.CreateProviderConnectionFull(
		lebrel.AccountRowID("a@example.com"), providers.LebrelID, providers.AuthTypeSessions,
		"a@example.com", nil, lebrelSecretRow().Data); err != nil {
		t.Fatalf("seed the account row: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/connections?provider=lebrel", nil)
	rec := httptest.NewRecorder()
	h.HandleGetConnections(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("the connections endpoint answered HTTP %d: %s", rec.Code, rec.Body.String())
	}
	for _, secret := range []string{lebrelTestSessionCookie, lebrelTestPassword, lebrelTestAPIKey} {
		if bytes.Contains(rec.Body.Bytes(), []byte(secret)) {
			t.Errorf("the connections endpoint leaks %q: %s", secret, rec.Body.String())
		}
	}
}
