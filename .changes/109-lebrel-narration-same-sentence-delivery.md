### Fixed
- **Lebrel narration detector: a delivery in the same sentence as the
  promise is no longer retried.** "I'll check the API and it returns 200"
  and "I'll read the config to confirm the port is 3177" already delivered
  their finding in the promising turn; the detector only looked for a
  delivery in the sentences after the first, so it spent a second turn of
  the account's allowance and could replace the delivered answer with a
  call. A claim inside a subordinate clause is still a promise — "I'll
  check if the port is open" and "I'll read the file that contains the
  config" are retried as before.
