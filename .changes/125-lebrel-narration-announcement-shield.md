### Fixed
- **An announcement can no longer shield the promise in front of it.** A
  headless analysis task on the lebrel native lane
  (`deepseek-v4.1-flash-uncensored`) died on 2026-12-13 at 23:50 WIB after
  402 log lines and two tool calls, and the client received this as the
  answer:

  > I'll map the structure, then read the core paths. Starting with the
  > entrypoints and the modules the brief names.

  EXIT:0, no final report. The first sentence is a promise the detector
  already reads. The second one shielded it: "Starting with the entrypoints
  and the modules the brief names" is an ANNOUNCEMENT — a gerund clause
  naming the step the model is about to take — but the claim verb "names"
  sits inside its own object, so the clause machinery read that segment as
  a finding. The reply counted as a delivery, the lane never reprompted,
  and the client got prose where a tool call was expected.

  A clause that opens on a gerund is now decided by the gerund, and the
  gerund decides by whether the clause carries a main verb of its own.
  "Starting with the entrypoints and the modules the brief names" is a
  gerund clause with no main verb, so it announces a step; "Reading the
  logs shows three errors in the router" has one, so it delivered. The
  claim verb inside an announcement's object is no longer read as the
  clause's main verb.

- **The 23:50 narration death is in the corpus.** The sentence the client
  received is now a corpus entry, so a later change to the rule cannot lose
  it again.

### Investigated
- **The death was a DETECTOR MISS, and the admission bound was not the
  cause.** The brief asked for the classification to be settled from the
  production metric and log before any code changed. The evidence, from the
  production ledger and the client's own session store, window
  23:40:41–23:42:08 WIB:

  - the client's session recorded three assistant turns and then went idle
    with outcome "succeeded";
  - the first two turns carried a tool call and the third carried none;
  - the third turn carried the narration sentence as its TEXT with
    `finish_reason` "stop";
  - the production ledger recorded four lebrel rows in the window, and the
    last one logged the narration sentence itself as the answer.

  So the narration never reached the reprompt ladder: the detector did not
  fire, so the lane handed the prose to the client as the answer. The
  other three candidates are ruled out:

  - **admission refusal** — the turn was a STREAMING request with the SSE
    preamble already on the wire, and only ~5 s of the 90 s first-byte
    budget spent when the narration arrived. The measured upstream turn
    cost on that pool was 37–44 s, so a reprompt fitted with room to
    spare, and the admission check said "go". The bound is unchanged, and
    the Cloudflare window math is why it does not need to change: the
    streaming preamble commits the response before the upstream work
    starts, so the edge's ~100 s origin timeout is spent on a live
    connection rather than on a pending request, and the non-streaming
    60 s ladder budget does not apply to a streaming turn.
  - **budget exhaustion** — the ladder never ran, so no attempt was spent.
    The ledger shows exactly one upstream turn on the reply that carried
    the narration.
  - **reprompt failure** — the same: the retry was never started.

  The classification is pinned as a test in
  `internal/proxy/executor/lebrel_narration_death_test.go`, including the
  admission check that would have admitted the reprompt.
