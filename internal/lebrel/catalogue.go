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

// catalogueEntry is one model in the upstream's catalogue.
type catalogueEntry struct {
	// ID is the model id, in the upstream's own `lebrel/…` form.
	ID string `json:"id"`
	// ModelID is the same id under the field the catalogue uses for it.
	ModelID string `json:"modelId"`
	// Selectable reports whether the free endpoint carries the model.
	Selectable bool `json:"selectable"`
	// Availability is the upstream's own word for the model's state.
	Availability string `json:"availability"`
}

// parseCatalogue extracts the model ids and their selectability.
//
// The upstream's catalogue nests the models under an `editions` list, and
// each entry carries the id in one of two fields. Both are read, and the
// entry is only counted once.
func parseCatalogue(body []byte) map[string]bool {
	var payload struct {
		Editions []catalogueEntry `json:"editions"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return map[string]bool{}
	}
	found := make(map[string]bool, len(payload.Editions))
	for _, entry := range payload.Editions {
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			id = strings.TrimSpace(entry.ModelID)
		}
		if id == "" || !strings.HasPrefix(id, "lebrel/") {
			continue
		}
		found[id] = entry.Selectable
	}
	return found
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
