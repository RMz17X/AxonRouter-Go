package lebrel

import (
	"testing"
)

// The catalogue's shape is the upstream's business, not the gateway's.
//
// The upstream nests its models under an `editions` list today. A parser
// that only knows that one shape answers an empty list the day the upstream
// nests it differently — and an empty list looks exactly like "the upstream
// carries nothing", so the provider page keeps showing a stale list with no
// sign that the live catalogue was never read.
func TestParseCatalogueFindsTheModelsWhereverTheySit(t *testing.T) {
	tests := []struct {
		name string
		body string
		want map[string]bool
	}{
		{
			name: "the upstream's own shape",
			body: `{"editions":[{"id":"lebrel/deepseek-v4.1-flash-uncensored","selectable":true},{"id":"lebrel/glm-5.3-flash","selectable":false}]}`,
			want: map[string]bool{
				"lebrel/deepseek-v4.1-flash-uncensored": true,
				"lebrel/glm-5.3-flash":                  false,
			},
		},
		{
			name: "a models list instead of editions",
			body: `{"models":[{"id":"lebrel/deepseek-v4.1-flash-uncensored","selectable":true}]}`,
			want: map[string]bool{
				"lebrel/deepseek-v4.1-flash-uncensored": true,
			},
		},
		{
			name: "the id under the modelId field",
			body: `{"editions":[{"modelId":"lebrel/deepseek-v4.1-flash-uncensored","selectable":true}]}`,
			want: map[string]bool{
				"lebrel/deepseek-v4.1-flash-uncensored": true,
			},
		},
		{
			name: "the models sit deeper in the document",
			body: `{"data":{"available":[{"id":"lebrel/deepseek-v4.1-flash-uncensored","selectable":true}]}}`,
			want: map[string]bool{
				"lebrel/deepseek-v4.1-flash-uncensored": true,
			},
		},
		{
			name: "a model of another provider is not ours",
			body: `{"editions":[{"id":"openai/gpt-4o","selectable":true}]}`,
			want: map[string]bool{},
		},
		{
			name: "a malformed payload answers nothing",
			body: `not json`,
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
					t.Errorf("parseCatalogue() is missing %q", id)
					continue
				}
				if selectable != want {
					t.Errorf("parseCatalogue()[%q] = %v, want %v", id, selectable, want)
				}
			}
		})
	}
}

// Only the models the free endpoint actually carries are offered.
func TestSelectableCatalogueLeavesTheClosedWindowsOut(t *testing.T) {
	catalogue := map[string]bool{
		"lebrel/deepseek-v4.1-flash-uncensored": true,
		"lebrel/glm-5.3-flash":                  false,
		"lebrel/qwen3.8-27b":                    true,
	}
	got := SelectableCatalogue(catalogue)
	if len(got) != 2 {
		t.Fatalf("SelectableCatalogue() = %v, want the two selectable models", got)
	}
	for _, id := range got {
		if id == "lebrel/glm-5.3-flash" {
			t.Error("the closed model was offered")
		}
	}
}
