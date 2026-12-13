### Fixed
- **The narration detector is inverted: a tool-declared turn with no tool
  call is now reprompted unless the reply is POSITIVELY a final answer.**
  Nine production narration deaths in two days (#105, #111, #114, #116,
  #118, #120, #121, #123, #125) each closed one sentence shape and each
  exposed the next one, because every fix ENUMERATED the ways a model can
  announce a step — and that set is open. The detector asked "does this
  reply announce a step that has not happened yet?" and answered it with a
  marker list, so it was always one verb short of the next one, and the verb
  it was short of is the one that ends the session.
  The rule now asks the other question, and it is answerable from a CLOSED
  set: **"does this reply PROVE that it delivered something?"** A reply that
  carries a delivered finding, a pointer (a path, a file:line reference, a
  link, a count with a unit, a code fence), a report, a concrete value, a
  refusal, a question, a completion marker, a promise to TALK, or a reply
  addressed to the client (a greeting or an instruction) is final, whatever
  else it says. **Everything else is a preamble**, whatever its wording.
  The promise machinery is unchanged and still decides two things — whether
  a promise is to ACT or to TALK, and whether a fragment is a greeting or an
  announcement — but it no longer decides the verdict on its own.
  Two new structural signals replace the promise lists:
  - a **GERUND CLAUSE** — the sentence opens on a gerund and carries no main
    verb, so it names the step the model is about to take. The test is the
    shape of the sentence, not the verb, so "Triangulating the collector
    routes" and "Adjudicating between the two implementations" are
    preambles without a list of gerunds to keep extending;
  - a **PLAN** — a chain of three or more fragments joined by commas, with
    no finite verb anywhere ("First the entry point, then the router, then
    the bridge.").
- **The reply of the production death of 2026-12-14 02:01 WIB is in the
  corpus.** The session was an AI Assistant headless analysis task on
  /workspaces/petanian running the lebrel native lane
  (`deepseek-v4.1-flash-uncensored`); it ran 270 log lines and died on
  > I'll start by mapping the real code surface before reading anything.
  EXIT:0, no final report. The sentence is now a corpus entry, so a later
  change to the rule cannot lose it again.
- **The label the first turn of that session answered with is in the
  corpus too.** The first turn answered "Repository bug analysis" — a noun
  phrase that names the task and delivers nothing, with no promise frame,
  no start-by and no gerund for the old rule to match. The old rule read it
  as an answer and moved on, and the session had no tool call to make. A
  label is now a preamble.
- **The budget, the admission bound and `tool_choice: "none"` are
  unchanged.** The reprompt budget is still three per narrated turn (#116),
  the first-byte and non-streaming ladder bounds are unchanged (#123/#125),
  and a request whose `tool_choice` forbids a call is still never
  reprompted.

### Investigated
- **The death of 2026-12-14 was NOT a detector miss: it was a reprompt that
  could not run.** The brief asked for the classification to be settled from
  the production metric and log before any code changed. The evidence is
  the production ledger and the production metric of the gateway that
  served the turn:
  - the ledger holds THREE lebrel rows for the session, and the third is
    the death: started 2026-12-14T02:01:46.144Z, 40,608 ms, 37,182 prompt
    tokens, 17 completion tokens, response
    "I'll start by mapping the real code surface before reading anything.",
    request id `req_7830ce7d3e85`;
  - that request carried a TOOL RESULT — its messages are
    `[system, user, assistant, tool]` — so the client had already run a tool
    and was waiting for the next step. The turn was streaming and the reply
    carried no tool call;
  - the production metric reads
    `narrated=2, recovered=1, failed(reason=retry_failed)=1, exhausted=0`.
    So the narration WAS detected (a detector miss moves no counter), the
    ladder RAN, one of the reprompts FAILED with `retry_failed`, and the
    three-attempt budget was never exhausted.
  The other three candidates are ruled out:
  - **admission refusal** — the turn was a STREAMING request with the SSE
    preamble already on the wire, and it spent ~40 s of the 90 s
    first-byte budget. The measured upstream turn cost on that pool was
    24 s and 41 s, so a reprompt fitted with room to spare, and the
    admission check said "go";
  - **budget exhaustion** — `exhausted=0`; the ladder did not spend its
    budget;
  - **detector miss** — `narrated=2`; the detector fired and the ladder
    ran.
  The classification is pinned as a test in
  `internal/proxy/executor/lebrel_narration_death_20261214_test.go`.
- **The inversion does not fix the failure that killed this session, and
  that is a capacity problem, not a detector problem.** A reprompt that
  cannot run is fixed in the account pool and the rotation, not in the
  detector: the operator reading the graph has to fix it there. The
  inversion is still the right change for the class of deaths the
  enumeration kept producing, and the brief asks for it regardless of the
  classification.
