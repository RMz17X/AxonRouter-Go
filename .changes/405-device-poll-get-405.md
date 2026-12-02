### Fixed

- **GET on a POST-only OAuth action now answers 405, not the misleading 400 "Unknown action".** `GET /api/oauth/{provider}/{action}` for `poll`, `exchange`, `register-session`, `manual-code`, and `bulk-jwt` returns `405 Method Not Allowed` (with `Allow: POST`) and names the POST route to use — e.g. `poll is a POST-only action; use POST /api/oauth/device/poll`. Previously, a POST rewritten to a GET by following a redirect fell through to the generic dispatcher and got `400 {"error":"Unknown action"}`. Truly unknown actions still answer 400.
