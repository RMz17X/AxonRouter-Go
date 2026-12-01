### Added

- free-pi (`fp/`) joins the hedge system with its own policy (75ms delay, 8 max attempts, dedicated rotating cursor) — the harvested fleet's first pick is often an expired credential, so racing a fresh slice of the pool beats waiting behind one account. Retunable per provider via `ProviderStrategies` (`hedgeEnabled` / `hedgeDelayMs` / `hedgeMaxAttempts`).
