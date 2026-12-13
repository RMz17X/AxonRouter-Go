### Fixed
- **A streaming Lebrel turn answers the edge before it starts the upstream
  work.** The native lane is slow by nature: the reply arrives as one
  encrypted blob after several sequential upstream turns — the initial one
  plus up to three narration retries — and none of that work produced a
  client byte. Behind Cloudflare, which answers `504` when an origin has not
  responded within about a hundred seconds, that silence WAS the response:
  a status the gateway never chose and never logged, on a turn that was
  healthy and merely slow.

  A streaming turn now writes an SSE comment (`: lebrel turn accepted`) and
  flushes it before the first upstream call, and a heartbeat keeps the
  connection warm while the ladder runs. A comment is not an event, so no
  client sees it and no answer is altered. The turn's first byte is
  immediate, and the client waits on a live stream instead of on a pending
  request.

  The cost is honest: the status is committed at that point. A failure after
  the commit can no longer become a `5xx`, so it is relayed in-band in the
  shape an OpenAI-compatible client already parses for a failed stream, and
  the error is marked so the fallback chain does not rotate.

- **A committed response is never rotated onto another account or combo
  member.** Rotating after the preamble would write a second status line and
  a second body onto a response the client is already reading. The account
  loop and both combo loops now stop on the new "response already started"
  sentinel, and the first-byte-timeout reclassification — which exists to
  keep a merely slow provider from being recorded as broken — skips a
  request whose response is already committed.

- **A narration reprompt is admitted only when the wait can still cover it.**
  The old check asked whether the first-byte budget was ALREADY gone, which
  is too late to help: a reprompt admitted with one second left started a
  turn that needs tens of seconds, the deadline fired in the middle of it,
  and the client waited the whole window for a narration the lane already
  had in hand.

  Admission now projects forward. The time the last turn actually took is
  the estimate, clamped to a twenty-second floor because a fast, short reply
  says little about what a turn carrying tool arguments costs on the same
  conversation. A non-streaming request is additionally held inside a
  sixty-second ladder budget, measured from the ladder's start — the first
  turn included, because that turn is part of the same silent wait — so the
  total stays well below the edge's origin timeout with room to write. A
  streaming request carries no such window: its preamble is already on the
  wire and only the first-byte deadline bounds it.

  A skip still returns the best prose the lane has, and now logs the
  elapsed time, the estimate, and which window refused. Both windows report
  the existing `first_byte_budget` reason, because they are the same
  operator problem — the wait ran out before the ladder did — and that keeps
  the reason set closed.

- **The 20:00 narration death is in the corpus.** The production run that
  ended at 20:00 WIB handed the client
  `I'll start by mapping the structure, then dig into the core paths.` and
  exited — the request reached the gateway, the sentence is one the
  structural rule fires on, and it was returned anyway. That sentence is now
  a corpus entry, so a later change to the rule cannot lose it.
