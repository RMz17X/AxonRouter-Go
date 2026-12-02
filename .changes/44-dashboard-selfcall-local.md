### Fixed

- Dashboard self-calls (connection Test, model scan, combo health check, request replay) now dial the gateway's own listener on loopback instead of the public origin, so they keep working behind deployments where the public origin is not reachable from inside the container (e.g. behind a tunnel). Previously every Test behind such a deployment answered `Test failed` within milliseconds even though the lane was healthy.
