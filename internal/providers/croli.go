package providers

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Croli — a first-class surface for the community `croli2api` bridge.
//
// The bridge turns one Croli account into a plain OpenAI-compatible endpoint
// (`/v1/chat/completions`, bearer = the bridge's own `--api-key`), so the
// provider here is deliberately thin: no upstream protocol of its own to
// emulate. What is Croli-specific and therefore belongs in code:
//
//   - the upstream lives wherever the operator runs the bridge, so the base URL
//     is a per-connection field (providerSpecificData.baseUrl), never a
//     registry constant — one bridge per account is the documented rotation
//     model;
//   - the model pool changes with the Croli pool, so the catalogue is
//     discovered from the bridge's own `/v1/models` instead of a static list;
//   - the failure vocabulary is the bridge's, and a dead channel must not be
//     read as a dead account (errorclassify_croli.go).

const (
	CroliID    = "croli"
	CroliAlias = "cr"
)

// CroliModelsPath is the discovery route on the bridge origin. The chat lane
// itself is completed by chatCompletionsURL from the stored host.
const CroliModelsPath = "/v1/models"

// FetchCroliModels reads one bridge's catalogue over its `/v1/models`.
//
// The bridge speaks OpenAI (`{"data":[{"id":...}]}`); the plain
// `{"models":[...]}` shape is accepted too so a future bridge revision does not
// silently blank the catalogue. Both the dashboard's provider page and the
// client-facing live-catalog path call this — one parser, not two that drift.
//
// origin is the bridge root ("http://127.0.0.1:8088"); anything after the host
// is dropped, because a stored URL may name a route and the discovery path is
// fixed.
//
// The caller supplies the client: a bridge URL is operator input, so the call
// must ride an SSRF-guarded transport (dashboard: croliDiscoveryClient, chat:
// the handler's client) with the loopback allowance on the context — croli is
// LocalByDesign. A nil client falls back to http.DefaultClient. The caller
// also owns the timeout: the dashboard wraps the call in croliDiscoverTimeout,
// the live catalog in croliCatalogHTTP.
func FetchCroliModels(ctx context.Context, client *http.Client, origin, key string) ([]string, error) {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return nil, fmt.Errorf("croli discovery needs the bridge URL")
	}
	if u, err := url.Parse(origin); err == nil && u.Scheme != "" && u.Host != "" {
		origin = u.Scheme + "://" + u.Host
	}
	origin = strings.TrimRight(origin, "/")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+CroliModelsPath, nil)
	if err != nil {
		return nil, fmt.Errorf("create croli discovery request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")

	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("croli discovery request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read croli discovery response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("croli discovery status %d: %.200s", resp.StatusCode, string(body))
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
	return nil, fmt.Errorf("croli discovery returned no models")
}
