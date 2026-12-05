## Fixed

- **Dashboard account search reads PostgreSQL directly.** The provider-detail and global searches filtered the stale-while-revalidate snapshot, so a connection the syncer inserted seconds ago was invisible to the very search looking for it until the next background reload. Searches now always see fresh rows; listings without a search keep the SWR path.
- **Locked accounts are visible again in the quota tracker.** The providers/client `active` filter treated a live per-model lock as account inactivity, hiding every locked account (two thousand on the MiniMax pool) from both the list and the search. Active now means `isActive = 1`; the lock still shows as the row's own countdown badge.
