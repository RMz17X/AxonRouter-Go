### Changed

- **Balance ranks are cached for 10 minutes** instead of 60 seconds, so the chat hot path runs the snapshot join at most once per provider per 10 minutes. The claim sweep refreshes the underlying table every six hours, so the longer cache trails it by nothing an operator can act on.
