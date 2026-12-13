### Fixed
- **One reprompt was not enough to save an agent session from a narrated
  turn.** A long analysis task on the Lebrel native lane died on its FIRST
  turn with "I'll start by mapping the repo structure, then read the core
  paths" — one sentence, no tool call, exit 0. The narration detector from
  #114 caught the shape correctly, and the reprompt fired; the problem was
  that the RETRY narrated too, and the lane then emitted the original answer
  — so the client saw a single narration and no call, exactly the dead
  session the reprompt existed to prevent. A model that narrates tends to
  narrate again: one retry is a coin flip, and the session died on the toss.
  The turn may now spend THREE reprompts, and each one escalates the
  instruction instead of repeating it. The first says what the reply must
  be; the second says what must NOT come before it ("do not write a single
  word before the tool call"); the last is maximally explicit and names the
  exact next action shape ("EMIT THE TOOL CALL NOW, NO PROSE BEFORE IT —
  the first characters of your reply must be {\"name\":"). That last wording
  is the lane's stand-in for a protocol's `tool_choice: "required"`: the
  upstream has no tools parameter, so a required-equivalent can only be
  expressed through the prompt convention, and neither the tool prompt ("reply
  with a single JSON object") nor the rule against narration ("never reply
  with narration alone") says that the call has to come FIRST. A model that
  narrates is obeying both of those rules and putting a sentence in front of
  the object.
  The bound is a COST bound and it is a real one: every reprompt is a real
  upstream turn, charged against the account's daily allowance (twenty
  turns a day on the free lane). The budget is spent only on turns that
  actually narrated, and a turn that carried a call is never reprompted. The
  first-byte budget is still checked before every attempt, so a narration
  that arrived at the end of the budget window cannot start a retry against
  an expired deadline.
  The guards from #114 are unchanged and still bite: a genuine answer — a
  delivered finding, a report, a plain reply that needs no tool data — is
  never reprompted, whatever shape it opens with. The empty-answer retry
  (#106) shares the budget and keeps its own words on every attempt, and
  `tool_choice: "none"` is still untouched: a client that asked for no call
  spends exactly one turn.
  When every attempt narrates, the client gets the LAST prose rather than an
  empty stop — an empty answer is read by an agentic client as "the model
  finished", and the session ends with nothing to show. The exhaustion is
  logged at WARN and counted on a new `router_tool_narrations_total`
  metric, which partitions the narration events into narrated, recovered,
  exhausted and failed, so an operator can see both how often the model
  narrates and how often the lane turns it back into a call.
