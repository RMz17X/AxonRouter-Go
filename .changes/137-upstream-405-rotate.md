### Fixed
- **An upstream 405 HTML error page now rotates accounts instead of
  killing the request.** The MiniMax Code edge answered one account with
  an Aliyun HTML 405 page while the lane served 200s on other accounts;
  405 classified as request-scoped, so nothing was locked, the same
  connection was retried, and the session died. A 405 whose body is an
  HTML page is now a retryable account failure with a transient
  cooldown: the request continues to the next candidate and the account
  rests. A 405 carrying a JSON API error stays request-scoped, and
  400/401/403 handling is unchanged.
