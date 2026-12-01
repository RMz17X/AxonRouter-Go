### Fixed

- **A dashboard model test now reports what the provider actually said.** The test reaches the
  provider by calling the gateway's own `/v1` lane over loopback, so it received the client-facing
  masking: `429` was relayed as `503 Upstream service temporarily busy, please retry`, and `402/403`
  as `503 … capacity temporarily exhausted`. A model at capacity, a rejected key and an exhausted
  quota therefore produced one identical sentence, which is exactly what a diagnostic button must not
  do. A per-process diagnostic token (`X-Axonrouter-Diagnostic`, constant-time compared) marks the
  probe, and the chat layer relays the upstream status and body verbatim for it while client traffic
  keeps the retry-friendly verdict. Every response also carries `X-Axonrouter-Upstream-Status`, so a
  rewritten status can be shown as `HTTP 401 (relayed as 503)`.
