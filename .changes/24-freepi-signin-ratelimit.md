### Fixed

- **free-pi sign-in stopped spending its own rate-limit budget.** free-pi limits its sign-in
  endpoints by IP, and the IP it sees is the gateway's — every dashboard user behind one gateway
  shares that budget. Each Connect click minted a fresh session, so a few clicks (or one impatient
  operator) exhausted it and the service answered `429 Too many attempts` for everyone until the
  window rolled over. One sign-in session per gateway is now reused while it is still valid
  (30 s freshness margin), so a repeat click returns the code already on screen instead of buying
  another attempt.
- **A 429 now says whose limit it is.** The error names the gateway's IP, quotes the service's own
  `retry_after_seconds` when it carries one, and points at the pasted-token door, which needs no
  sign-in at all.
