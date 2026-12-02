### Fixed

- **Dashboard refreshes on tab focus (#41).** Returning to a visible tab (or refocusing the window) reloads the connection list, so accounts added from another tab, device, or CLI flow show up without a manual reload. Event-driven, not a poll; an in-flight load is never doubled and rapid focus/blur is throttled to one load per 3 seconds.
