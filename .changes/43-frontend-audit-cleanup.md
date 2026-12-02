### Fixed

- EndpointView no longer fetches settings twice: settings are single-sourced from the App.svelte prop and synced via `$effect`, and `loadStatus` only fetches tunnel status. The five settings toggles share one `patchBooleanSetting` helper with the same optimistic flip and rollback on error.
- ApiKeysTable replaces the three native `confirm()` dialogs (rotate, delete, delete selected) with the shared `ConfirmModal`, with the same confirmation messages.
