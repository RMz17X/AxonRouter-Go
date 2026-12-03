### Fixed

- Dashboard OAuth ingest: `POST /api/connections` now folds top-level `accessToken`, `refreshToken`, `tokenType`, `email`, `expiresIn`, and `expiresAt` into `data` when absent, keeping refresh tokens and expiry intact for collector-synced accounts.
- MiniMax Code error policy: added `"invalid access token"` to `minimaxCodeAuthFailureMarkers` so connections that cannot be refreshed on 401 are deactivated cleanly instead of staying active and retrying 401.
