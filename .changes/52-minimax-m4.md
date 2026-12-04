### Added

- **MiniMax-M4 on every MiniMax lane.** `minimax` / `mm`, `minimax-cn`, `minimax-code` / `mmc` and `minimax-code-global` / `mmg` now publish `MiniMax-M4`, the 2.74T natively multimodal flagship released 2026-12-03. Declared capabilities: vision + video input, reasoning always on (`low`/`medium`/`high`/`xhigh`/`max`, default `max`, no disable switch — `none` answers HTTP 400), tools. The mcode lanes declare the mavis catalogue default 400,000 context / 128,000 output (1M is an opt-in higher-usage window); the platform API lanes declare 1,000,000 / 262,144. The Anthropic lanes keep `claude-adaptive` (`output_config.effort`); the API-key lanes use `openai` (`reasoning_effort`). Web search rides the provider's existing `webSearch` service kind, so no new route was needed.

### Fixed

- **MiniMax-M3.1-Flash and M4 cost accounting.** Neither id had a pricing row, so both fell through to the `MiniMax-*` wildcard at $0.50 in / $2.00 out. Added the published rates: M3.1 Flash $0.15 / $0.60 with $0.015 cache reads, M4 $0.80 / $3.10 with $0.05 cache reads. M3.1 Flash was previously over-charged ~3.3×.
