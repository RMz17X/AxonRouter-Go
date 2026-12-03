package providers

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
