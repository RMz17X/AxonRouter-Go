### Fixed
- **The Lebrel narration detector now decides by SHAPE, and a reprompt that
  could not run says why.** An AI Assistant analysis task on
  `/workspaces/petanian` ran 979 log lines and many tool calls on 2026-12-13
  (production 1.10.151) and then died with

      I'll start by mapping the real structure and then reading the core
      paths (collector routes/storage, worker engine/journal, bridge).

  EXIT:0, no final report. That is the fifth narration death shape in one
  day (#105, #111, #114, #116, #118 each closed the previous one), and the
  closing rate was the symptom: every fix enumerated one sentence shape, and
  the ways a model can announce a step are OPEN — read, search, understand,
  assess, identify, triage, correlate, map, survey, and whatever verb comes
  next. Five fixes in a day is a whack-a-mole with the model holding the
  hammer.

  **The cause was measured, not guessed.** The production metric
  `router_tool_narrations_total` on `api.gateway` at 1.10.151 reads:

      narrated  = 9
      recovered = 8
      failed    = 1
      exhausted = 0   (the series is absent from the scrape)

  and that settles it:

  - `narrated = 9` means the detector FIRED on nine turns. A detector MISS
    records nothing at all — the miss path returns before any counter is
    incremented — so this death was **not** a detector miss. The production
    sentence is in the corpus test and the detector catches it.
  - `exhausted = 0` means the three-reprompt ladder was never exhausted. No
    turn burned all three reprompts and still narrated. So this death was
    **not** 3-reprompt budget exhaustion either.
  - `failed = 1` is the death: a reprompt that **could not run**. The lane
    detected the narration, went to spend a retry, and the retry never
    produced an answer — so the client got the original narration and the
    session died exactly where it would have died without the reprompt.

  The first-byte budget was **not** the reason the retry could not run: every
  Lebrel request sits in the `<=30s` duration bucket (`count=10`,
  `sum=84.94s`) while the first-byte budget is 90 s
  (`internal/handlers/chat/first_byte_deadline.go:54`), so the budget was
  nowhere near spent. The retry's own upstream turn failed — the pool was
  out of turns, or the upstream refused it.

  So the fix is the structural rule, plus the visibility that was missing
  from the failure.

- **The rule now decides by STRUCTURE, not by sentence shape.** The detector
  asks two questions instead of one. The word-shaped rule it had is kept
  whole, and it stays the precise one about the sentences it knows. The new
  half asks what KIND of thing the reply is, and every signal in it is a
  measurement or a closed marker — never "which verb did the model pick":

  - **LENGTH and STRUCTURE.** A final report is long, multi-paragraph, and
    carries findings — file:line references, paths, lists, counts. A
    narration death is one to three sentences.
  - **CONVERSATION STATE.** If the client just sent tool results, the task is
    mid-flight: the client ran a tool and is waiting for the NEXT step, so a
    short reply that delivers no finding is a preamble. This is the signal
    the word-shaped rule cannot have — it does not read the reply, it reads
    the conversation the client sent, and the client knows something the
    reply does not.
  - **COMPLETION MARKERS versus open-ended promise markers.** A reply that
    announces it is going to TALK about what it found is an answer, because
    talking IS the work the client asked for.

  The rule fires only when ALL of it holds: tools are declared in the
  request, AND the reply contains no tool call, AND the reply is NOT a
  plausible final answer.

  The consequence is that a promise whose action verb the rule has never
  seen is caught, because the promise FRAME is a closed shape — "I'll start
  by", "Let me", "Before …", "Time to" — and a model can invent a new way
  to act but not a new way to say "I am about to". And a preamble that names
  NO step at all ("Continuing with the worker engine.") is caught too, which
  is the shape the word detector could not reach at all.

- **A genuine final answer is never reprompted, and that is pinned from
  both sides.** The false positive is the expensive mistake: it spends a turn
  of the account's daily allowance AND throws a delivered answer away. The
  corpus test carries every production answer shape — a long report with
  findings, a short direct answer to a direct question, the delivered shapes
  from #114, and courtesy closings — and every one of them must survive the
  rule, both on the first turn and mid-flight. A refusal is an answer too:
  "I cannot access the network" tells the client what the model cannot do,
  and that is the end of its turn.

- **The corpus.** Every production narration sentence from #105, #111, #114,
  #116, #118 and the 2026-12-13 14:45 death is collected verbatim in
  `internal/proxy/executor/tool_narration_corpus_test.go` and must reprompt.
  The answer corpus sits beside it and must not.

- **The finding markers were reading shapes that are not findings, and each
  one turned a production narration into a delivery.** A bare slash was read
  as a PATH — "collector routes/storage" is two nouns the model was naming,
  not a file, and the production sentence names three of them. A bullet was
  read as a LIST OF FINDINGS, so "- I'll start by mapping the repository"
  read as a delivery. Any code fence was read as CODE, so a promise inside a
  fence read as a delivery. A LINK was only read when it was the whole
  reply, so "See https://example.com/docs for the details" read as a
  preamble. A QUESTION back to the client read as a preamble too, so "Which
  file should I open first?" was reprompted.

  Each of those was a real false positive, and each is now pinned in
  `internal/proxy/executor/tool_narration_notnarration_test.go`.

- **The rule carries no open-ended verb list anywhere.** The segment scan
  needed a list of past participles — "searched", "looked", "opened" — to
  find the subject a later clause shares, and that was the verb list this
  change exists to remove: "I grepped the repo and located the handler"
  would have slipped past it. The shared subject is now found
  STRUCTURALLY: a sentence that opens with a first-person pronoun, and a
  finite verb recognised by its "-ed" shape rather than by a list of
  spellings. A model that reaches for a fresh participle does not slip past
  it either.

- **The mid-flight rule must not reprompt an answer it cannot read.** A
  review of this branch found the rule reaching every short reply that
  matched none of the finality markers, so a legitimate short answer was
  reprompted: "Run the tests first.", "Use the bash tool.", and — on a lane
  that serves an uncensored model endpoint and plausibly receives prompts in
  more than one language — "Le port est 3177." and "Der Port ist 3177."

  The reply must now OPEN like an ANNOUNCEMENT: a gerund that continues
  ("Continuing with…", "Reading the…", "Moving on to…") or a
  fragment-initial function word ("Now the…", "Next, the…", "On to the…").
  Both sets are closed, and that is the point — a model can invent a new
  way to ACT, but it cannot invent a new way to open a fragment. The
  announcements the rule exists to reach still reprompt.

- **A lead-in no longer hides the answer behind it.** The lead-in recursion
  discarded a computed structural verdict and reset the conversation state,
  and the structural markers are anchored at the start of a reply: "Okay.
  42." was reprompted while "42." was not, and "Okay. I cannot access the
  network." was reprompted while the bare form was not. A lead-in is now
  stripped before the structural check, and what follows it is what gets
  read. A reply that IS a lead-in and nothing else is left exactly as the
  word-shaped rule found it.

- **A reprompt that could not run now says why.** `failed` covered three
  different causes — the request's first-byte budget was gone, the retry's
  own upstream turn failed, or no reason was recorded — so an operator
  reading the graph saw one number and three possible causes, and the
  production death is one of them. The outcome now carries a `reason` label
  (`first_byte_budget`, `retry_failed`) and the WARN line carries it too, so
  the graph answers "what would I have to fix" on its own.

  The reprompt budget from #116 is **unchanged**: three reprompts per
  narrated turn, each escalating, each a real upstream turn charged against
  the account's daily allowance (twenty a day on the free lane), and the
  first-byte budget still checked before every attempt. It is not raised
  here, and it did not cause this death.
