### Fixed

- **Breaker 503 never reaches clients (#36).** A 503 — the local breaker's synthesized verdict and a genuine upstream 503 — is relayed as a retryable 429 (`upstream_rate_limited`, `Retry-After: 1`); the real status stays on `X-Axonrouter-Upstream-Status` and dashboard probes keep the verbatim path.
- **Diagnostic probes bypass the breaker.** A dashboard model test skips the provider breaker and semaphore, so an operator can probe a tripped provider back to health instead of being answered by the breaker itself.
- **Playground chat shows the real upstream verdict.** The dashboard playground (operator surface) is marked diagnostic too, so it sees the upstream's verbatim answer and can get past an open breaker — the same rule the model test got in 43d5fd2fb.
