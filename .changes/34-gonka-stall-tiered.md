### Changed

- **Gonka stall cooldown escalates 10s → 60s → 5min per provider+model.** A model
  that keeps saturating the same cluster is parked on an escalating ladder
  instead of being retried every 10 seconds forever (the tiered-stall treatment
  OBF gives its egresses); one clean success resets the ladder to the bottom.
  The connection lock in the fallback path follows the same tier.
- **Catalogue fix.** gonka24's real `/v1/models` (verified live with a harvested
  key) answers bare lowercase ids — `glm-5.3-flash`, `deepseek-v4-flash-0731`,
  `minimax-m2.7` — not dahl's vendor-prefixed ids; the static catalogue in
  `registry_models.go` and `web/src/lib/models.ts` was corrected before first
  deploy.

### Added

- **Hedge candidates are now measurable.** New metric
  `router_hedge_candidates_total{provider,model,outcome}` counts won / lost /
  aborted candidates, so the hedge win rate is visible in `/metrics`.
- **Race tests pin the hedge semantics end to end**
  (`internal/integration/hedging_race_test.go`): first-written-body-wins, and a
  header-only candidate never wins the race.
