### Fixed
- **The quota page's richest-first order now knows every MiniMax account's
  balance, not only the ones somebody opened the quota page for.**
  The order reads the credits balance stored with the account's check-in
  ledger, and that column was written only by a dashboard quota read. Every
  account nobody had opened the quota page for had no stored balance, so it
  ranked as unknown and landed at the bottom — with thousands of MiniMax
  accounts behind one gateway, the solvent ones sat on a later page while
  the operator looked for an account that could still pay.
  The auto-claim sweep already reads every active MiniMax account's balance
  on each run and stores it in the snapshot table the video lane ranks by.
  The quota page did not read that table. The split was the bug: the sweep
  knew the balance of every account, and the page ranked on the one store
  the sweep never wrote.
  The order now reads the sweep's snapshot first and falls back to the
  check-in ledger, so an account the sweep has reached is ranked by the
  amount the sweep last saw. The sweep's read and the page's read also
  converge from now on: every balance the sweep records is written to both
  stores, so the page's ranking keeps up with the sweep's instead of
  drifting behind it.
  An account whose balance is unknown still ranks last. An unknown balance
  is not a zero balance, and the two are not interchangeable: one means
  "not read yet", the other means "read, and there is nothing left".
