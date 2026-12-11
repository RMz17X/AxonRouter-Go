package providers

import "strings"

// aliasesByCanonical is the inverse of ProviderAliasMap: every resolution
// alias that names a canonical provider id. It is built once in init, after
// every package-level table is initialised, so the composition helpers below
// do not walk the whole alias map per published model.
var aliasesByCanonical map[string][]string

func init() {
	aliasesByCanonical = make(map[string][]string, len(ProviderAliasMap))
	for alias, canonical := range ProviderAliasMap {
		if alias == "" || canonical == "" {
			continue
		}
		aliasesByCanonical[canonical] = append(aliasesByCanonical[canonical], alias)
	}
}

// PublishedAlias returns the prefix a provider's models are published under:
// the registry alias when it declares one (lebrel, fal, ps), otherwise the
// canonical id. It is the publication counterpart of ResolveAlias, which maps
// an incoming prefix back onto the canonical id.
func PublishedAlias(providerKey string) string {
	return GetProviderAlias(ResolveAlias(providerKey))
}

// modelQualifiers lists every prefix a published model id may carry for the
// provider named by providerKey: the key itself, its canonical id, the alias it
// is published under, and every resolution alias that names the same provider.
func modelQualifiers(providerKey string) []string {
	canonical := ResolveAlias(providerKey)
	qualifiers := make([]string, 0, 4+len(aliasesByCanonical[canonical]))
	seen := make(map[string]bool, 4+len(aliasesByCanonical[canonical]))
	add := func(q string) {
		if q == "" || seen[q] {
			return
		}
		seen[q] = true
		qualifiers = append(qualifiers, q)
	}
	add(providerKey)
	add(canonical)
	add(GetProviderAlias(canonical))
	for _, alias := range aliasesByCanonical[canonical] {
		add(alias)
	}
	return qualifiers
}

// maxQualifierDepth bounds the collapse loop. A legacy id can carry the same
// provider qualifier more than once (lebrel/lebrel/<model>, lb/lebrel/<model>),
// but no real id nests it deeper than a handful of levels, and the bound keeps a
// pathological input from turning a listing into a loop.
const maxQualifierDepth = 4

// BareModelID returns modelID without a leading qualifier the provider already
// owns. It is what turns "lebrel/deepseek-v4.1-flash-uncensored" (the registry
// catalogue carries the prefix) and the legacy "lb/lebrel/<model>" into the bare
// model id, so the published form is composed exactly once.
//
// extra qualifiers are stripped too, for callers whose published prefix is not
// derived from the provider table: a connection's custom prefix, or a
// compatible node's public alias.
func BareModelID(providerKey, modelID string, extra ...string) string {
	bare := strings.TrimSpace(modelID)
	qualifiers := append(modelQualifiers(providerKey), extra...)
	for depth := 0; depth < maxQualifierDepth; depth++ {
		stripped := false
		for _, q := range qualifiers {
			rest, ok := strings.CutPrefix(bare, q+"/")
			if !ok || rest == "" {
				continue
			}
			bare = rest
			stripped = true
			break
		}
		if !stripped {
			break
		}
	}
	return bare
}

// ComposeModelID composes the id a provider publishes for one of its models:
// "<published alias>/<bare model>". It is the one place every listing, info and
// dashboard path should build a public model id, so a catalogue entry that
// already carries its provider prefix is not published doubled
// (fal-ai → fal/fal-ai/…, lebrel → lebrel/lebrel/…).
func ComposeModelID(providerKey, modelID string) string {
	published := PublishedAlias(providerKey)
	if published == "" {
		published = providerKey
	}
	return published + "/" + BareModelID(providerKey, modelID)
}
