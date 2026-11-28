### feat(mistral-vibe): add verified Vibe CLI models to the catalog

- Added `mistral-vibe-cli-latest`, `mistral-vibe-cli-fast`, `mistral-vibe-cli-with-tools` and `mistral-large-4` to the `mistral-vibe` model catalog (backend + dashboard), verified live against `api.mistral.ai/v1` with HTTP 200 responses.
- Added a `Tools` capability pattern for `mistral-vibe-cli-*` so the Vibe CLI models can be routed to tool-using combos.
