### feat(quota): the MiniMax Code quota page lists the richest accounts first, across every page
The quota page ordered MiniMax Code accounts by priority, and the richest-first
sort it showed was computed from the quota rows of the twenty accounts the
page happened to hold. With thousands of MiniMax accounts behind one gateway,
the solvent ones sat on page 40 — the operator had to page through the list to
find an account that could still pay.
The credits balance each account reports is now stored on every successful
MiniMax quota read, and the providers/client list can order by it: the two
MiniMax Code filters request that order, so page one leads with the accounts
that hold the most credits across ALL accounts, not just the current page. The
in-page richest-first sort stays as the live refinement on top of it.
An account whose balance has never been read is not a zero-balance account:
its balance stays unknown, and unknown balances sort last until the first read
populates them. No backfill job runs — the order fills in as the quota tracker
reads the accounts.
