### Fixed

- Model-lock resets now clear the speed-layer overlay too: `reset-status`
  calls `ClearConnectionModelLocks` (blob + overlay) after writing the reset,
  and `unlock-model` with `?model=` calls `UnlockConnectionModel` (blob lock,
  gone stamp, overlay). Previously only the blob half was cleared, so the
  selector — which consults the overlay first — kept skipping the connection
  while the dashboard showed the lock as gone.
