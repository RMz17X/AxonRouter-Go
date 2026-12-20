### Fixed
- **The 405-HTML account sentence is exactly one day, and the account is
  never disabled for it.** PR #137 parked a 405-HTML account for the
  30-second transient cooldown, short enough for the same edge-broken
  account to be re-picked and kill another session minutes later. The
  cooldown is now exactly 24 hours, unclamped by reset readings scraped
  from the HTML page. A 405 says nothing about the credential: only a
  401 / invalid_grant verdict may disable an account, and this class
  never deactivates.
