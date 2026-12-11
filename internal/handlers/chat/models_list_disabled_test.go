package chat

import (
	"testing"

	"axonrouter/proxy/internal/providers"
)

// The dashboard stores a disabled model under the id its grid shows — and the
// grid shows the catalogue id. For a provider whose catalogue carries its own
// prefix (lebrel/…, fal-ai/…) that is the PREFIXED form, while the listing
// looks the gate up by the BARE id it composed from the same catalogue entry.
//
// Before the fix the two never met: the operator turned a Lebrel model off in
// the dashboard and /v1/models still served it.
func TestDisabledModelSetMatchesBothSpellings(t *testing.T) {
	tests := []struct {
		name    string
		alias   string
		stored  string
		wantOn  []string
		wantOff []string
	}{
		{
			name:   "prefixed lebrel id",
			alias:  "lb",
			stored: "lebrel/deepseek-v4.1-flash-uncensored",
			// The listing composes and looks up the bare form.
			wantOn:  []string{"deepseek-v4.1-flash-uncensored"},
			wantOff: []string{"glm-5.3-flash-uncensored"},
		},
		{
			name:    "bare lebrel id",
			alias:   "lb",
			stored:  "deepseek-v4.1-flash-uncensored",
			wantOn:  []string{"deepseek-v4.1-flash-uncensored"},
			wantOff: []string{"glm-5.3-flash-uncensored"},
		},
		{
			name:    "prefixed fal id",
			alias:   "fal",
			stored:  "fal-ai/flux/schnell",
			wantOn:  []string{"flux/schnell"},
			wantOff: []string{"flux/dev"},
		},
		{
			name:    "plain id is untouched",
			alias:   "ds",
			stored:  "deepseek-v4-pro",
			wantOn:  []string{"deepseek-v4-pro"},
			wantOff: []string{"deepseek-v4-flash"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set := disabledModelSet(tt.alias, []string{tt.stored})
			for _, id := range tt.wantOn {
				if !set[id] {
					t.Errorf("disabled set %v does not contain the listed form %q", set, id)
				}
			}
			for _, id := range tt.wantOff {
				if set[id] {
					t.Errorf("disabled set %v contains the unrelated model %q", set, id)
				}
			}
		})
	}
}

// A catalogue id that legitimately contains a slash (nvidia/nemotron-…,
// openrouter/free) is looked up by the listing in its BARE form too — the
// listing strips the provider's own qualifier before it asks the gate. The
// disabled set has to carry that form, or the row would not take effect.
//
// The stripping is the provider's own qualifier only: a catalogue id that
// carries a DIFFERENT provider's prefix (nvidia's "nvidia/nemotron-…" under
// the "kcf" alias, say) keeps its shape, so one disabled row cannot take a
// sibling model down with it.
func TestDisabledModelSetKeepsLegitimateSlashes(t *testing.T) {
	// The listing's own lookup for the nvidia catalogue entry.
	alias := providers.GetProviderAlias("nvidia")
	lookup := providers.BareModelID("nvidia", "nvidia/nemotron-3-ultra-550b-a55b", alias, "nvidia")
	if lookup != "nemotron-3-ultra-550b-a55b" {
		t.Fatalf("the listing looks the model up as %q, want the bare form", lookup)
	}

	set := disabledModelSet("nvidia", []string{"nvidia/nemotron-3-ultra-550b-a55b"})
	if !set["nvidia/nemotron-3-ultra-550b-a55b"] {
		t.Errorf("the stored id must stay in the set: %v", set)
	}
	if !set[lookup] {
		t.Errorf("the set must carry the form the listing looks up (%q): %v", lookup, set)
	}
	// A sibling model keeps its own identity.
	if set["nemotron-3-ultra-550b-a55b:free"] {
		t.Errorf("the set must not carry a sibling model: %v", set)
	}
}

// The published prefix is what the listing composes, so the bare form of a
// prefixed stored id must be the model's own id — not one of its neighbours.
func TestDisabledModelSetUsesThePublishedPrefix(t *testing.T) {
	stored := providers.ComposeModelID(providers.LebrelID, "deepseek-v4.1-flash-uncensored")
	if stored != "lebrel/deepseek-v4.1-flash-uncensored" {
		t.Fatalf("the published id is %q, want the canonical one", stored)
	}
	set := disabledModelSet("lb", []string{stored})
	if !set["deepseek-v4.1-flash-uncensored"] {
		t.Errorf("disabled set %v does not carry the bare form the listing looks up", set)
	}
}
