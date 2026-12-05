## Fixed

- **MiniMax Code: a successful claim now releases the account's credit locks.** The 48h credit-exhaustion lock outlived the claim that refilled the balance it was written against — an account holding credits sat in cooldown while its claim button answered "already claimed". A successful claim clears the connection's transient model locks and rate-limit park in the same breath; the durable `modelGone_*` verdicts stay.
- **MiniMax Code auto-claim sweep runs every 12 hours by default** (was 6h). `MINIMAX_AUTO_CLAIM_INTERVAL` still overrides.
