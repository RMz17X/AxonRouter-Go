### Fixed

- **Freebuff initial session admission no longer sends instance-only continuity headers.** `setFreebuffAdmissionHeaders` now omits `x-freebuff-multi-session` and `x-freebuff-purchase-continuity` on initial `POST /api/v1/freebuff/session/admission` requests where no `x-freebuff-instance-id` exists yet (matching the Freebuff CLI `0.2.38` client). Previously, sending `x-freebuff-purchase-continuity: 1` without an instance ID caused upstream to reject chat completions with `400 {"error":"invalid_request","message":"Desktop purchase admission requires an instance id."}`.
