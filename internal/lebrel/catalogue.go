package lebrel

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// FetchCatalogue reads the upstream's model catalogue.
//
// The upstream publishes, per model, whether the free encrypted endpoint
// actually carries it (`selectable`). The catalogue is the free tier's
// window: a model whose window is closed answers 404 on every turn, so
// offering it would hand a client a model that cannot work.
//
// The catalogue is read without a session: the endpoint is public, and a
// native connection's session is a credential this package must not spend
// on a catalogue read.
func (c *Client) FetchCatalogue(ctx context.Context) (map[string]bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+ModelsPath, nil)
	if err != nil {
		return nil, fmt.Errorf("lebrel: build the catalogue request: %w", err)
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lebrel: fetch the catalogue: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("lebrel: read the catalogue: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Body: body,
			Message: fmt.Sprintf("catalogue failed: HTTP %d", resp.StatusCode)}
	}
	return parseCatalogue(body), nil
}

// parseCatalogue extracts the model ids and their selectability.
//
// The upstream's catalogue nests the models under an `editions` list, and
// each entry carries the id in one of two fields. The payload is walked
// recursively rather than read from one fixed key, because the upstream is
// free to nest its catalogue differently and a parser that only knows one
// shape answers an empty list — which looks exactly like "the upstream
// carries nothing" and leaves the provider page showing a stale list.
//
// Every dict that names a lebrel model is collected, wherever it sits in
// the document.
func parseCatalogue(body []byte) map[string]bool {
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return map[string]bool{}
	}
	found := map[string]bool{}
	walkCatalogue(payload, found)
	return found
}

// walkCatalogue collects the model entries out of a decoded catalogue.
//
// The walk is depth-first over every dict and list in the document. A dict
// that names a lebrel model is recorded with its selectability; the walk
// continues into it, so a model that carries its own metadata is still
// found.
func walkCatalogue(node any, found map[string]bool) {
	switch typed := node.(type) {
	case map[string]any:
		if id := catalogueModelID(typed); id != "" {
			selectable, _ := typed["selectable"].(bool)
			found[id] = selectable
		}
		for _, value := range typed {
			walkCatalogue(value, found)
		}
	case []any:
		for _, item := range typed {
			walkCatalogue(item, found)
		}
	}
}

// catalogueModelID returns the lebrel model id a catalogue entry names.
//
// The upstream names a model in more than one field, and the fields do not
// always agree: an entry can carry a release id next to the model id the
// free endpoint is served under (`release-lebrel/deepseek-…` beside
// `lebrel/deepseek-…`). Reading the first field and giving up when it does
// not start with "lebrel/" lost the model that actually serves, because the
// release id shadowed the real one.
//
// Only an id that STARTS with "lebrel/" is ours: one that merely contains
// it ("release-lebrel/…") is a release artifact, not a model id. Both
// candidate fields are therefore inspected, and the first one carrying a
// lebrel id wins.
func catalogueModelID(entry map[string]any) string {
	for _, field := range []string{"id", "modelId"} {
		value, ok := entry[field].(string)
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(value)
		if strings.HasPrefix(trimmed, ModelPrefix) {
			return trimmed
		}
	}
	return ""
}

// SelectableCatalogue returns the free-tier models the upstream currently
// carries.
//
// A model the upstream marks unselectable is left out: publishing it would
// offer a client a model that answers 404 on every turn. A model the
// catalogue does not mention is left out too — the catalogue is the
// upstream's own list of what the free endpoint serves, so a model that is
// not in it is not on the free endpoint.
func SelectableCatalogue(catalogue map[string]bool) []string {
	out := make([]string, 0, len(catalogue))
	for id, selectable := range catalogue {
		if !selectable {
			continue
		}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
