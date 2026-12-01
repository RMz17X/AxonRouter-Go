package providers

// gonkaNodes are the Gonka-network inference nodes this gateway treats as one
// mechanism: they run the same cluster software, answer the same wire shapes
// (model_concurrency 429s, "available tokens exhausted" 402s) and share the
// same operational profile — many small accounts, per-model GPU concurrency
// ceilings, rapid queue fluctuation. Dahl was the first; gonka24 is the same
// origin (dahl itself started as a gonka24 node).
//
// The set is closed on purpose (§4.D): a new Gonka node is added here once,
// and every chat-layer special case reads this predicate instead of growing
// another literal comparison.
var gonkaNodes = map[string]bool{
	"dahl":    true,
	"gonka24": true,
}

// IsGonkaNode reports whether a provider id (raw alias or canonical) names a
// Gonka-network inference node.
func IsGonkaNode(providerID string) bool {
	return gonkaNodes[ResolveAlias(providerID)]
}
