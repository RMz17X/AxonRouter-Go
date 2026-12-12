### Fixed
- **A refused Lebrel request no longer walks the pool.** The upstream's agent
  route answers `agent_request_failed` for a request it will not accept. That
  is a property of the REQUEST, not of the account — every account in the
  pool is asked the same question and gets the same answer — so the rotation
  now stops on it instead of asking every account in turn. Each attempt spent
  a turn of that account's daily allowance, so one unanswerable request could
  spend a whole pool's daily budget: 216 accounts, 216 turns, and the pool
  out of turns for the rest of the day. The client is told what was refused
  (a 400 carrying the upstream's own code) rather than a bare, unreadable
  refusal, and nothing is parked — the refusal says nothing about the model,
  the account or the credential, so a cooldown would take a working connection
  out of service over a request the client can fix.

- **The Lebrel lane reads the Responses dialect.** The gateway's own
  `/v1/responses` entry converts a Responses request into the Chat shape
  before it reaches this lane, so a Responses client is normally served. The
  lane itself read `messages` and nothing else, so a body that carried
  `input` and reached it unconverted was read as an empty conversation and
  the client was told the request carried no message. The lane now reads
  whichever dialect the body carries, and a Responses `function_call` /
  `function_call_output` pair is folded into the same call-and-result
  convention the Chat shape's `assistant.tool_calls` and `role: "tool"` turns
  are folded into.
