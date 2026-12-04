### Fixed

- **Account search reads PostgreSQL directly, so a just-synced account is found immediately.** Search used to filter the stale-while-revalidate snapshot, so an account the syncer inserted seconds ago was invisible to the very search looking for it. An explicit search now runs against the database (same identity fields, paginated, with an honest total); plain listings still ride the snapshot.
- **Locked accounts stay visible in the quota tracker.** The "active" bucket used to exclude any row carrying a live per-model lock, which hid thousands of enabled accounts whose only state was one parked model. "Active" now means the row is enabled (`isActive = 1`); the lock still shows on the row as its own countdown badge.
