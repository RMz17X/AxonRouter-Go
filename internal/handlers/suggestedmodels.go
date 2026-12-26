package handlers

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"axonrouter/proxy/internal/handlerutil"
	"axonrouter/proxy/internal/pricing"
	"axonrouter/proxy/internal/providers"
	"axonrouter/proxy/internal/proxy"
)

// suggestedModel mirrors the shape returned by the Next.js
// /api/providers/suggested-models endpoint.
type suggestedModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextLength *int64 `json:"contextLength,omitempty"`
}

// Port of the FILTERS map in
// src/app/api/providers/suggested-models/filters.js (upstream 9router).
var (
	knownFreeOpencodeModels = pricing.KnownFreeModels
	deadFreeOpencodeModels  = map[string]bool{"deepseek-v4-flash-free": true}
)

func getString(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func getFloat(m map[string]any, key string) (float64, bool) {
	switch v := m[key].(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

func getBool(m map[string]any, key string) bool {
	if b, ok := m[key].(bool); ok {
		return b
	}
	return false
}

func filterOpenRouterFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		pricing, _ := m["pricing"].(map[string]any)
		clen, ok := getFloat(m, "context_length")
		if !ok || clen < 200000 {
			continue
		}
		if pricing == nil || getString(pricing, "prompt") != "0" || getString(pricing, "completion") != "0" {
			continue
		}
		n := int64(clen)
		out = append(out, suggestedModel{ID: getString(m, "id"), Name: getString(m, "name"), ContextLength: &n})
	}
	sort.Slice(out, func(i, j int) bool {
		var a, b int64
		if out[i].ContextLength != nil {
			a = *out[i].ContextLength
		}
		if out[j].ContextLength != nil {
			b = *out[j].ContextLength
		}
		return a > b
	})
	return out
}

func filterOpencodeFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		if id == "" || deadFreeOpencodeModels[id] {
			continue
		}
		free := strings.HasSuffix(id, "-free")
		if !free {
			for _, k := range knownFreeOpencodeModels {
				if id == k {
					free = true
					break
				}
			}
		}
		if !free {
			continue
		}
		out = append(out, suggestedModel{ID: id, Name: id})
	}
	return out
}

func filterAirforceFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		if id == "" {
			continue
		}
		free := getString(m, "tier") == "free" || strings.HasSuffix(id, ":free")
		if !free || !getBool(m, "supports_chat") {
			continue
		}
		if mt := getString(m, "media_type"); mt != "" && mt != "chat" && mt != "text" {
			continue
		}
		name := getString(m, "name")
		if name == "" {
			name = id
		}
		sm := suggestedModel{ID: id, Name: name}
		if clen, ok := getFloat(m, "context_length"); ok {
			n := int64(clen)
			sm.ContextLength = &n
		}
		out = append(out, sm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// filterMinimaxCode reads MiniMax Code's live catalogue. Its shape is an
// object, not a model list:
//
//	{providers:[{providerId:"minimax", config:{models:{<id>:{name, limit, …}}}}]}
//
// so the payload is unwrapped here rather than in the fetch, where every other
// provider's filter receives a flat array.
func filterMinimaxCode(envelopes []map[string]any) []suggestedModel {
	for _, env := range envelopes {
		providers, _ := env["providers"].([]any)
		for _, raw := range providers {
			p, ok := raw.(map[string]any)
			if !ok || getString(p, "providerId") != "minimax" {
				continue
			}
			config, _ := p["config"].(map[string]any)
			models, _ := config["models"].(map[string]any)
			out := make([]suggestedModel, 0, len(models))
			for id, rawModel := range models {
				m, ok := rawModel.(map[string]any)
				if !ok || id == "" {
					continue
				}
				sm := suggestedModel{ID: id, Name: getString(m, "name")}
				if sm.Name == "" {
					sm.Name = id
				}
				if limit, ok := m["limit"].(map[string]any); ok {
					if clen, ok := getFloat(limit, "context"); ok && clen > 0 {
						n := int64(clen)
						sm.ContextLength = &n
					}
				}
				out = append(out, sm)
			}
			sort.Slice(out, func(i, j int) bool { return contextLengthOf(out[i]) > contextLengthOf(out[j]) })
			return out
		}
	}
	return []suggestedModel{}
}

func filterNousFree(models []map[string]any) []suggestedModel {
	nousModels := providers.NormalizeNousFreeModels(models)
	out := make([]suggestedModel, 0, len(nousModels))
	for _, m := range nousModels {
		out = append(out, suggestedModel{
			ID:            m.ID,
			Name:          m.Name,
			ContextLength: m.ContextLength,
		})
	}
	return out
}

// filterCommandCodeFree keeps Command Code's free tiers. Its catalogue carries
// no pricing block, so a zero-credit model is signalled only by a trailing
// ":free" or "-free" on the id — reflection/beam:free, stealth/glyph-cluster:free
// and poolside/laguna-s-2.1-free are the ones live today. The same convention
// filterOpencodeFree reads, without its dead-id table: Command Code has never
// published an id that answers "unavailable".
func filterCommandCodeFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		if id == "" {
			continue
		}
		if !strings.HasSuffix(id, ":free") && !strings.HasSuffix(id, "-free") {
			continue
		}
		name := getString(m, "name")
		if name == "" {
			name = id
		}
		sm := suggestedModel{ID: id, Name: name}
		if clen, ok := getFloat(m, "context_length"); ok {
			n := int64(clen)
			sm.ContextLength = &n
		}
		out = append(out, sm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// filterVercelFree keeps Vercel AI Gateway's zero-priced chat models. Its
// catalogue spells the price keys input/output rather than openrouter's
// prompt/completion, and the window context_window rather than context_length,
// so filterOpenRouterFree cannot be reused as-is.
//
// The 200k floor is what separates the free tier from the free *evaluation*
// tier: Vercel also zero-prices four baseten/convai evaluation models at
// 8k–16k context, and a row that small is not a chat seat an operator would
// add to a combo. Probing live leaves five language models above the floor —
// nvidia/nemotron-3.5-lightning-free, poolside/laguna-s-2.1-free,
// reflection/beam, reflection/beam-free and stealth/glyph-cluster.
func filterVercelFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		if id == "" {
			continue
		}
		pricing, _ := m["pricing"].(map[string]any)
		if pricing == nil || getString(pricing, "input") != "0" || getString(pricing, "output") != "0" {
			continue
		}
		clen, ok := getFloat(m, "context_window")
		if !ok || clen < 200000 {
			continue
		}
		name := getString(m, "name")
		if name == "" {
			name = id
		}
		n := int64(clen)
		out = append(out, suggestedModel{ID: id, Name: name, ContextLength: &n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// filterFreePiFree keeps free-pi's allowance-covered seats. Its catalogue
// (GET /client-version) is an envelope — {min, latest, models:[…]} — that the
// handler already unwraps, and each row names its own access tier rather than
// pricing: `free: true` or `access: "free_unlimited"` for a seat the daily
// allowance covers, `access: "premium_only"` for one paid from credits. The
// `section: "defense"` and `section: "private"` rows are the CLI's separate
// providers ("free-pi-defense" / "free-pi-private"), which this gateway does
// not register, so they stay out of the suggestion list.
func filterFreePiFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		section := getString(m, "section")
		if id == "" || section == "defense" || section == "private" {
			continue
		}
		access := getString(m, "access")
		if !getBool(m, "free") && !strings.HasPrefix(access, "free") {
			continue
		}
		// The feed can bench a seat without removing it (`unavailable`), which is
		// also what a `model_at_capacity` refusal means at request time: the row
		// stays in the catalogue, the picker just stops offering it.
		if getBool(m, "unavailable") {
			continue
		}
		name := getString(m, "display_name")
		if name == "" {
			name = getString(m, "name")
		}
		if name == "" {
			name = id
		}
		out = append(out, suggestedModel{ID: id, Name: name})
	}
	return out
}

// contextLengthOf reads an optional context window for sorting.
func contextLengthOf(m suggestedModel) int64 {
	if m.ContextLength == nil {
		return 0
	}
	return *m.ContextLength
}

var (
	suggestedModelsAllowOnce sync.Once
	suggestedModelsAllowMap  map[string]struct{}
	// allowSuggestedModelURL validates feedURL against the provider registry's
	// declared ModelsFetcher URLs. Replaced only by tests serving local httptest feeds.
	allowSuggestedModelURL = isAllowedSuggestedModelURL
	// suggestedModelsClient reuses a pooled SSRF-safe transport across requests
	// so private/loopback/link-local targets are blocked even after DNS resolution.
	suggestedModelsClient = &http.Client{
		Timeout:   15 * time.Second,
		Transport: proxy.NewFallbackTransport(proxy.NewSafeTransport()),
	}
)

func isAllowedSuggestedModelURL(rawURL string) bool {
	suggestedModelsAllowOnce.Do(func() {
		allowed := make(map[string]struct{}, len(providers.ProviderRegistry))
		for _, meta := range providers.ProviderRegistry {
			if meta.ModelsFetcher != nil && meta.ModelsFetcher.URL != "" {
				allowed[strings.TrimSpace(meta.ModelsFetcher.URL)] = struct{}{}
			}
		}
		suggestedModelsAllowMap = allowed
	})
	_, ok := suggestedModelsAllowMap[strings.TrimSpace(rawURL)]
	return ok
}

// HandleSuggestedModels serves GET /api/providers/suggested-models?url=..&type=..,
// proxying a provider's public model catalog through one of the upstream
// FILTERS and returning { data: [...] } (empty array on any failure).
func HandleSuggestedModels(w http.ResponseWriter, r *http.Request) {
	feedURL := r.URL.Query().Get("url")
	filterType := r.URL.Query().Get("type")
	if feedURL == "" || filterType == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Missing url or type")
		return
	}

	var filter func([]map[string]any) []suggestedModel
	switch filterType {
	case "openrouter-free":
		filter = filterOpenRouterFree
	case "opencode-free":
		filter = filterOpencodeFree
	case "airforce-free":
		filter = filterAirforceFree
	case "minimax-code":
		filter = filterMinimaxCode
	case "nous-free":
		filter = filterNousFree
	case "commandcode-free":
		filter = filterCommandCodeFree
	case "vercel-free":
		filter = filterVercelFree
	case "freepi-free":
		filter = filterFreePiFree
	default:
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Unknown filter type")
		return
	}

	if !allowSuggestedModelURL(feedURL) {
		handlerutil.WriteJSONError(w, http.StatusForbidden, "URL is not an allowed provider catalog")
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, feedURL, nil)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": []suggestedModel{}})
		return
	}
	resp, err := suggestedModelsClient.Do(req)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": []suggestedModel{}})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": []suggestedModel{}})
		return
	}

	var payload any
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil || json.Unmarshal(body, &payload) != nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": []suggestedModel{}})
		return
	}
	var raw []any
	if obj, ok := payload.(map[string]any); ok {
		if d, ok := obj["data"].([]any); ok {
			raw = d
		} else if d, ok := obj["models"].([]any); ok {
			raw = d
		} else if _, isEnvelope := obj["providers"]; isEnvelope {
			// MiniMax Code's catalogue is an object, not a model list. It rides
			// in as a single-element array so every filter keeps the same
			// array-in contract and only this one unwraps it.
			raw = []any{obj}
		}
	} else if arr, ok := payload.([]any); ok {
		raw = arr
	}
	models := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			models = append(models, m)
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": filter(models)})
}
