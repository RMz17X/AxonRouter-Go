### Fixed
`internal/lebrel/chat.go` — the native Lebrel lane reads the upstream's
**sealed** refusals now.

The upstream seals its error bodies with the same transport it seals its
answers with: a refusal arrives as an encrypted chunk stream with the
response nonce in the `Ehbp-Response-Nonce` header. The lane read that
body as ciphertext, so the refusal's own words were invisible.

That matters because the upstream answers `model_not_allowed` with HTTP
400 for a model the free endpoint does not carry — and that text is the
only evidence that the MODEL is at fault, not the account. Read as
ciphertext, the refusal looked like an ordinary 400: the account rotation
moved on to the next account and the whole pool was burned before the
first-byte deadline (90 s) turned the turn into a 504.

Measured on the production pool (133 accounts) on 2026-12-12:

- `lebrel/deepseek-v4.1-flash-uncensored` → HTTP 200 (5 s)
- `lebrel/glm-5.3-flash-uncensored` → HTTP 400 `model_not_allowed`
- `lebrel/qwen3.8-27b-uncensored` → HTTP 400 `model_not_allowed`
- the `lebrel-free` combo → HTTP 504 after 91 s

`lebrelOpenErrorBody()` opens the error body with the session that sealed
the request, so the code and message the error carries are the upstream's
own. The body travels as plaintext too, because the consumers that decide
whose fault a failure is read the BODY, not the code. When the body
cannot be opened — the nonce is missing, the ciphertext is damaged — the
raw body is kept: an unreadable refusal is still a refusal.

With the refusal readable, `ErrModelNotAllowed` matches again: the native
lane stops at the first account instead of spending the pool, and the
router parks the MODEL rather than the accounts.
