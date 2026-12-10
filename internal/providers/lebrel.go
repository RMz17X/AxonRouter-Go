package providers

// Lebrel — a first-class surface for the self-hosted Lebrel bridge.
//
// lebrel.ai has no free inference API: an inference key (`leb_live_…`) only
// spends prepaid credit, and a free account answers `402 insufficient_quota`.
// The free allowance — 20 chat turns per account per day — is only reachable
// through the session cookie on the encrypted web endpoint, so an operator
// runs a small bridge that holds the account pool and speaks plain
// OpenAI-compatible HTTP to whoever points at it.
//
// The provider here is deliberately thin, exactly like Croli (croli.go): the
// bridge is the upstream, so there is no Lebrel protocol left to emulate.
// What is Lebrel-specific and therefore belongs in code:
//
//   - the bridge lives wherever the operator runs it, so the base URL is a
//     per-connection field (providerSpecificData.baseUrl), never a registry
//     constant;
//   - the model pool is whatever the bridge's own free tier currently
//     serves — the upstream marks a model `selectable` only while its free
//     window is open, so the catalogue is discovered from the bridge's
//     `/v1/models` instead of a static list;
//   - the failure vocabulary is the bridge's, and a dead model must not be
//     read as a dead account (errorclassify_lebrel.go).

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	LebrelID    = "lebrel"
	LebrelAlias = "lb"
)

// LebrelModelsPath is the discovery route on the bridge origin. The chat
// lane itself is completed by chatCompletionsURL from the stored host.
const LebrelModelsPath = "/v1/models"

// FetchLebrelModels reads one bridge's catalogue over its `/v1/models`.
//
// The bridge speaks OpenAI (`{"data":[{"id":…}]}`); the plain
// `{"models":[…]}` shape is accepted too so a future bridge revision does not
// silently blank the catalogue. Both the dashboard's provider page and the
// client-facing live-catalog path call this — one parser, not two that drift.
//
// origin is the bridge root ("http://127.0.0.1:8897"); anything after the host
// is dropped, because a stored URL may name a route and the discovery path is
// fixed.
//
// The HTTP client is supplied by the caller, and the fetch is bounded by the
// caller's context: this package cannot build the SSRF-guarded transport
// (internal/proxy imports internal/providers, so the reverse import would be
// a cycle), and a bare &http.Client{} here would dial operator-supplied
// bridge URLs — including metadata/LAN targets — with the bridge key
// attached. Callers pass their guarded client (dashboard:
// lebrelDiscoveryClient; live catalog: ChatHandler.Client).
func FetchLebrelModels(ctx context.Context, origin, key string, client *http.Client) ([]string, error) {
	if client == nil {
		return nil, fmt.Errorf("lebrel discovery needs an HTTP client")
	}
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return nil, fmt.Errorf("lebrel discovery needs the bridge URL")
	}
	if u, err := url.Parse(origin); err == nil && u.Scheme != "" && u.Host != "" {
		origin = u.Scheme + "://" + u.Host
	}
	origin = strings.TrimRight(origin, "/")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+LebrelModelsPath, nil)
	if err != nil {
		return nil, fmt.Errorf("create lebrel discovery request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lebrel discovery request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read lebrel discovery response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lebrel discovery status %d: %.200s", resp.StatusCode, string(body))
	}

	var openai struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &openai); err == nil && len(openai.Data) > 0 {
		out := make([]string, 0, len(openai.Data))
		for _, m := range openai.Data {
			if id := strings.TrimSpace(m.ID); id != "" {
				out = append(out, id)
			}
		}
		return out, nil
	}

	var plain struct {
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(body, &plain); err == nil && len(plain.Models) > 0 {
		return plain.Models, nil
	}
	return nil, fmt.Errorf("lebrel discovery returned no models")
}
