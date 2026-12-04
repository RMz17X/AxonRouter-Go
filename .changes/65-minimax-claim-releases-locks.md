### Fixed

- **A successful MiniMax claim releases the account's credit locks.** A claim tops the balance up, so any credit-exhaustion lock written against the old balance is stale by definition — yet the 48h lock outlived the refill and the claim button kept answering "already claimed". The transient model locks and the account rate-limit park are now cleared in the same breath as the claim; durable `modelGone_*` verdicts stay. The auto-claim sweep interval moves from 6h to 12h.
