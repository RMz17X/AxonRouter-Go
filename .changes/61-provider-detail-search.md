### Added

- **Provider detail search spans the whole database.** While a search is applied, matches from other providers appear in a panel below the search bar — each with its provider badge and active indicator, one click away from that provider's page. The roster still shows this provider's own matches.
- **Decluttered connection rows.** The per-row lock icon, priority chevron swaps, double scroll, and synthetic `#0` priority tag are gone — priority is set in the edit modal, and pagination owns the list length. Search bar widened to 256px with an in-field icon and a placeholder that states its scope.

### Fixed

- **Stale global-search responses no longer overwrite newer results**, and the "searching other providers" indicator shows on the first search too.
- **Removed the now-dead `api.reorderConnection` client method** (its only caller was the removed chevron swap).
