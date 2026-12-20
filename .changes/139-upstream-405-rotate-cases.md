### Fixed
- **The 405 rotation is now pinned by end-to-end cases, on the lane the
  incident happened on.** PRs #137 and #138 made an upstream 405 HTML
  error page rotate accounts instead of killing the request, and made
  the account park for a day. The behaviour itself was proved only
  through the classifier: no case drove the account-fallback loop
  against a real 405, so nothing held the rotation, the lock, the
  cooldown, the "never the same connection twice in one request" rule
  or the "a 400 JSON error still fails fast" rule in place.
  The cases now drive `handleAccountFallback` against a fake upstream
  that answers the measured Aliyun page (`<!doctypehtml>…
  errors.aliyun.com…`), and they pin:
  - a 405 HTML page on candidate A rotates to candidate B and the
    request succeeds there;
  - the account that answered 405 is locked and cooled down, and the
    healthy account is left alone;
  - no connection is dialled twice in one request, and the rotation
    sweep does not hand back the account that just failed — the
    production run dialled that same account three times at 22:18:48
    and twice more at 22:18:50 before the request died;
  - when every candidate answers 405, the upstream error is returned
    once, with the upstream's own status and body;
  - the MiniMax Code lane itself rotates — the incident ran on
    `minimax-code-global`, whose executor speaks the Claude Messages
    wire, so a case on the OpenAI wire does not speak for it;
  - a 400 JSON API error still fails fast and locks nothing, and a 405
    carrying a JSON API error stays request-scoped.
  The cases skip cleanly when no scratch database is configured, the
  same contract every DB-backed suite in this repo keeps.
