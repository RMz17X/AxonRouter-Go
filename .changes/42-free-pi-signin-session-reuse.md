### Fixed

- **A spent free-pi sign-in session is dropped on every terminal poll verdict (#42).** `already_used`, `denied`, `consent_required`, `expired`, and any other refusal now forget the cached session, so the next Connect click mints a fresh one instead of reusing a dead session until its clock expiry. Pending outcomes (network trouble, 429, 5xx, pending poll) keep the session.
