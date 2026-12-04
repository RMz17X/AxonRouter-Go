### Added

- **MiniMax Code chat candidates are ordered by the credits snapshot.** After the strategy sweep, `minimax-code` / `minimax-code-global` candidates with a fresh (≤24h) solvent snapshot lead richest-first; unknown or zero-balance accounts keep their incoming order behind them. The video lane already ordered by the same snapshot; chat now rides the same evidence.
- **Balance ranks are cached for 60 seconds** so the chat hot path does not run the snapshot join on every request.
