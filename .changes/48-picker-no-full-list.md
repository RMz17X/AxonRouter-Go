### Changed

- **Model pickers no longer pull the full connections table.** `PersonaModal` and
  `CliToolsView` fetched `GET /api/connections` unfiltered — 60,505 rows / 31 MB in
  production — only to feed `resolveModelPickerGroups`, which derives the same
  provider set and account counts from `providerStats` that `loadPickerExtras`
  already fetches when the picker opens. The fetch and its state are removed from
  both views; the picker builds identical groups from the stats.
