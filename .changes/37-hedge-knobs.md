### Fixed

- **Hedge strategy knobs survive the settings parser (#37).** `hedgeEnabled`, `hedgeDelayMs`, `hedgeMaxAttempts` and the new `HedgeAdmissionMs` override are carried through the provider-strategy parse instead of being silently dropped, so the dashboard's hedge settings reach the routing code; pointer semantics keep an explicit false/zero as a decision, not an absence. `SetProviderStrategy` persists the same knobs on write.
- **Gonka stall cooldown decays.** Saturations more than 10 minutes apart restart the 10s → 60s → 5min ladder instead of parking the model for 5 minutes on unrelated transients.
