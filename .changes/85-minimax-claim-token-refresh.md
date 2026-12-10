### Fix: the MiniMax daily auto-claim sweep renews its token

The nightly MiniMax Code check-in sweep never claimed anything: every run
ended in `MiniMax Code sign-in refused (minimax signin status: HTTP 401)`,
and the Quota Tracker kept offering a Claim button the sweep could not
reach. The quota panel looked healthy at the same time — it refreshes its own
credential — which is why the failure read as a claim bug rather than a token
bug.

The cause was in the claim lane itself: it read `accessToken` off the row and
presented it, and nothing on that path ever renewed it. MiniMax Code access
tokens live about an hour and the sweep runs every twelve, so the sweep
presented a token that had expired long before. The row's expiry stamp was
often missing too, and a row without a parseable `expiresAt` is skipped by the
background refresher — so the token was never renewed anywhere.

- **The claim lane renews the token.** A refused sign-in triggers one refresh
  and one retry with the fresh token, the way the quota route already did.
  The refresh re-reads the row first, because MiniMax Code refresh tokens are
  single-use and rotate on every exchange — spending a stale one answers
  `invalid_grant` and signs the account out for good.
- **The rotated token is persisted.** The access token, the rotated refresh
  token and the expiry land on the row in one write, so the background
  refresher picks the account up from then on.
- **The `apiKey` copy is healed.** MiniMax Code's login writes the access
  token into both fields and the chat path presents `apiKey`, so a row whose
  copy had drifted kept sending the dead token on every chat request.
- **A dead grant parks the account.** A refresh the provider refuses for good
  disables the connection and asks for a re-login, instead of spending a call
  on it every twelve hours forever.
- **The sweep no longer touches the API-key `minimax` provider.** That lane
  has no sign-in and no daily reward; resolving it to the Code sign-in API
  sent its connections to a site they do not belong to. The Quota Tracker
  stopped offering it a Claim button for the same reason.

Verified against the live account: with the token aged out, the unpatched
gateway answers `HTTP 502` ("sign-in refused") and the patched one answers
`HTTP 200` with the real check-in status, the sweep reports `0 errors`, and
the row comes back with a fresh token, a mirrored `apiKey` and a valid
twelve-hour expiry.
