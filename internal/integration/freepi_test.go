//go:build integration

package integration

import (
	"net/http"
	"testing"

	"axonrouter/proxy/internal/providers"
)

// TestFreePiChatRoutesWithItsRegistryHeaders pins the free-pi wiring a client
// depends on: `free-pi/<model>` resolves against the registry catalogue, the
// bare model id reaches the upstream, the connection's token is presented as a
// bearer, and the two headers the CLI always sends (x-client-version, and the
// ad-context opt-out, since a gateway serves no ads) are on the request.
//
// The upstream is the harness fake, not api.freepi.ai: the point is the gateway
// side of the contract. A live call still needs the operator's freepi.ai session
// token, which is the connection's API key here.
func TestFreePiChatRoutesWithItsRegistryHeaders(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-free-pi", "free-pi", "free-pi Integration", upstream, "fp-session-jwt")

	res := env.Post(t, "/v1/chat/completions", ChatBody("free-pi/particle", false))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	sent := upstream.Last(t)
	if got := sent.Model(t); got != "particle" {
		t.Errorf("upstream model = %q, want \"particle\" (the free-pi/ prefix is a routing concept)", got)
	}
	if got, want := sent.Header.Get("Authorization"), "Bearer fp-session-jwt"; got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
	if got, want := sent.Header.Get("x-client-version"), providers.FreePiClientVersion; got != want {
		t.Errorf("x-client-version = %q, want %q", got, want)
	}
	if got := sent.Header.Get("x-ad-context"); got != "none" {
		t.Errorf("x-ad-context = %q, want \"none\" (the CLI's opt-out value)", got)
	}
	// The gateway is one long-lived free-pi session: a stable per-process id,
	// the same value on every request, standing in for the CLI's session id.
	if got, want := sent.Header.Get("x-session-id"), providers.FreePiSessionID(); got == "" || got != want {
		t.Errorf("x-session-id = %q, want the process's stable session id %q", got, want)
	}
}

// TestFreePiAliasRoutesToTheSameProvider covers the short prefix the dashboard
// prints (`fp/<model>`). The alias table and the registry entry are separate
// maps, so a provider can be registered and still be unreachable by the prefix
// its own picker shows.
func TestFreePiAliasRoutesToTheSameProvider(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-free-pi", "free-pi", "free-pi Integration", upstream, "fp-session-jwt")

	res := env.Post(t, "/v1/chat/completions", ChatBody("fp/glm-5.3-flash", false))
	if res.Status != http.StatusOK {
		t.Fatalf("POST with the fp/ alias = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	if got := upstream.Last(t).Model(t); got != "glm-5.3-flash" {
		t.Errorf("upstream model = %q, want \"glm-5.3-flash\"", got)
	}
}
