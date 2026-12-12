package lebrel

import (
	"reflect"
	"testing"
)

// The upstream's live catalogue names a model in a field of its own and
// carries a release id beside it.
//
// The release id ("release-lebrel/deepseek-…") is NOT the model id the free
// endpoint is served under, and it does not start with "lebrel/" — it only
// contains it. A reader that takes the first id field it finds and gives up
// when it does not look like one of ours loses the model that actually
// serves, and the dashboard then reports zero selectable models while the
// free tier is in fact carrying one.
func TestParseCatalogueReadsTheModelIdBesideAReleaseId(t *testing.T) {
	body := `{"editions":[` +
		`{"id":"release-lebrel/deepseek-v4.1-flash-uncensored","modelId":"lebrel/deepseek-v4.1-flash-uncensored","selectable":true,"availability":"online"},` +
		`{"id":"lebrel/glm-5.3-flash-uncensored","modelId":"lebrel/glm-5.3-flash-uncensored","selectable":false,"availability":"paused"},` +
		`{"id":"lebrel/qwen3.8-27b-uncensored","modelId":"lebrel/qwen3.8-27b-uncensored","selectable":false,"availability":"paused"}` +
		`]}`

	want := map[string]bool{
		"lebrel/deepseek-v4.1-flash-uncensored": true,
		"lebrel/glm-5.3-flash-uncensored":       false,
		"lebrel/qwen3.8-27b-uncensored":         false,
	}

	got := parseCatalogue([]byte(body))
	if len(got) != len(want) {
		t.Fatalf("parseCatalogue() found %d models, want %d: %v", len(got), len(want), got)
	}
	for id, wantSelectable := range want {
		selectable, ok := got[id]
		if !ok {
			t.Errorf("parseCatalogue() is missing %q: %v", id, got)
			continue
		}
		if selectable != wantSelectable {
			t.Errorf("parseCatalogue()[%q] = %v, want %v", id, selectable, wantSelectable)
		}
	}
}

// The discovery answers with the models the free tier actually carries, so
// the release id must not shadow the one model that is online.
func TestSelectableCatalogueOffersTheModelBehindTheReleaseId(t *testing.T) {
	body := `{"editions":[` +
		`{"id":"release-lebrel/deepseek-v4.1-flash-uncensored","modelId":"lebrel/deepseek-v4.1-flash-uncensored","selectable":true,"availability":"online"},` +
		`{"id":"lebrel/glm-5.3-flash-uncensored","modelId":"lebrel/glm-5.3-flash-uncensored","selectable":false,"availability":"paused"},` +
		`{"id":"lebrel/qwen3.8-27b-uncensored","modelId":"lebrel/qwen3.8-27b-uncensored","selectable":false,"availability":"paused"}` +
		`]}`

	want := []string{"lebrel/deepseek-v4.1-flash-uncensored"}

	got := SelectableCatalogue(parseCatalogue([]byte(body)))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SelectableCatalogue() = %v, want %v", got, want)
	}
}

// Which field carries the model id is the upstream's business: either one
// may be the only one there. What matters is that the model is found, and
// that an id which merely CONTAINS the lebrel namespace is not mistaken for
// a model id.
func TestParseCataloguePicksTheFieldThatNamesTheModel(t *testing.T) {
	tests := []struct {
		name string
		body string
		want map[string]bool
	}{
		{
			name: "the model id is the only id field",
			body: `{"editions":[{"modelId":"lebrel/deepseek-v4.1-flash-uncensored","selectable":true}]}`,
			want: map[string]bool{
				"lebrel/deepseek-v4.1-flash-uncensored": true,
			},
		},
		{
			name: "the id field is the only id field",
			body: `{"editions":[{"id":"lebrel/deepseek-v4.1-flash-uncensored","selectable":true}]}`,
			want: map[string]bool{
				"lebrel/deepseek-v4.1-flash-uncensored": true,
			},
		},
		{
			name: "a release id is not a model id",
			body: `{"editions":[{"id":"release-lebrel/deepseek-v4.1-flash-uncensored","selectable":true}]}`,
			want: map[string]bool{},
		},
		{
			name: "a model of another provider is not ours",
			body: `{"editions":[{"id":"openai/gpt-4o","selectable":true}]}`,
			want: map[string]bool{},
		},
		{
			name: "another provider's model id field is not ours either",
			body: `{"editions":[{"modelId":"openai/gpt-4o","selectable":true}]}`,
			want: map[string]bool{},
		},
		{
			name: "a release id beside a foreign model id stays foreign",
			body: `{"editions":[{"id":"release-openai/gpt-4o","modelId":"openai/gpt-4o","selectable":true}]}`,
			want: map[string]bool{},
		},
		{
			name: "the lebrel id wins over a release id in the other field",
			body: `{"editions":[{"id":"release-lebrel/deepseek-v4.1-flash-uncensored","modelId":"lebrel/deepseek-v4.1-flash-uncensored","selectable":true}]}`,
			want: map[string]bool{
				"lebrel/deepseek-v4.1-flash-uncensored": true,
			},
		},
		{
			name: "the id field wins when both name a lebrel model",
			body: `{"editions":[{"id":"lebrel/glm-5.3-flash-uncensored","modelId":"lebrel/deepseek-v4.1-flash-uncensored","selectable":false}]}`,
			want: map[string]bool{
				"lebrel/glm-5.3-flash-uncensored": false,
			},
		},
		{
			name: "an entry that names no model is not recorded",
			body: `{"editions":[{"name":"some edition","availability":"paused"}]}`,
			want: map[string]bool{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseCatalogue([]byte(tt.body))
			if len(got) != len(tt.want) {
				t.Fatalf("parseCatalogue() found %d models, want %d: %v", len(got), len(tt.want), got)
			}
			for id, want := range tt.want {
				selectable, ok := got[id]
				if !ok {
					t.Errorf("parseCatalogue() is missing %q: %v", id, got)
					continue
				}
				if selectable != want {
					t.Errorf("parseCatalogue()[%q] = %v, want %v", id, selectable, want)
				}
			}
		})
	}
}
