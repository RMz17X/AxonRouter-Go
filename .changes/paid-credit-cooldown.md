### Fixed
- **An account whose plan cannot serve the model is now parked, and the request rotates instead of dying.**
  An upstream error saying the model "requires paid credit" or is "not
  available on the free layer" is a verdict on the ACCOUNT's plan, not on the
  request: the same request is served by another account of the pool that
  carries the paid tier. With no rule for that sentence the classification
  fell through to the transient fallback, so the account stayed in the
  rotation and the turn died on a request another account could have
  answered.
  The sentence now classifies as account-level credit exhaustion: the
  account is parked on the one-hour quota cooldown and the request rotates
  to the next candidate. The account is never deactivated — a plan that
  cannot pay comes back with the tier, which is a different verdict from a
  dead credential, and the matcher is checked before the spent-credential
  rule so a 402 carrying that sentence is not read as a revoked key.
