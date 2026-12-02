### Fixed

- **Free-pi connections are named from the account handle again (#40).** The sign-in door labels the row from the `/me` handle and the paste-a-token door resolves it live from the pasted token; a dead token or a failed lookup falls back to the `free-pi`, `free-pi 2`, … series. Reverts the series naming from `d8f71a34d` by owner order; the account anchor (a re-login merges into the same row) is unchanged.
