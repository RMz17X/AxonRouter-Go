### Fixed

- **MiniMax credit sort reads the amount from `total`, not `remaining`.** The backend balance row carries the amount in `total` (no `remaining` key), so the richest-first sort read `undefined` for every account and fell back to label order. The card sort and the quota-table sort now use the same `remaining ?? total` hedge the credit display uses; accounts without a credit row stay behind the known ones.
