### feat(antigravity): update agy CLI identity to v1.5.20 and add Gemini 4 Hydrogen models

- Bumped `AntigravityCLIVersion` to `1.5.20` (changelist `1012564305` unchanged).
- Added `gemini-4-hydrogen`, `gemini-4-hydrogen-low`, `gemini-4-hydrogen-medium`, `gemini-4-hydrogen-high`, and `gemini-4-hydrogen-xhigh` to the Antigravity model catalog, translator synonyms/upstream IDs, thinking levels, pricing, dashboard quota allowlist, and UI model list.
- Preserved `xhigh` effort resolution for Antigravity models that publish an `-xhigh` backend ID while continuing to fold `xhigh` onto `high` for models without it.
