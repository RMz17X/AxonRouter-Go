### Fixed
- **The Lebrel narration rule must not reprompt an answer it cannot read.**
  The structural narration rule shipped in v1.10.152 (#120) decides by shape
  rather than by sentence, and it widened the set of replies the lane
  reprompts: a short reply that delivers no finding is a preamble when the
  conversation says the task is mid-flight.

  The widening was too wide. A review of #120 found the rule reaching every
  short reply that matched none of the final-answer markers, so a legitimate
  short answer was reprompted: "Run the tests first.", "Use the bash tool.",
  and — on a lane that serves an uncensored model endpoint and plausibly
  receives prompts in more than one language — "Le port est 3177." and "Der
  Port ist 3177."

  A reprompt of a delivered answer is the expensive mistake: it spends a turn
  of the account's daily allowance (twenty turns a day on the free lane) AND
  throws the answer away.

  The reply must now OPEN like an ANNOUNCEMENT: a gerund that continues
  ("Continuing with…", "Reading the…", "Moving on to…") or a
  fragment-initial function word ("Now the…", "Next, the…", "On to the…").
  Both sets are closed, and that is the point — a model can invent a new way
  to ACT, but it cannot invent a new way to open a fragment. The
  announcements the rule exists to reach still reprompt.

- **A lead-in no longer hides the answer behind it.** The lead-in recursion
  discarded a computed structural verdict and reset the conversation state,
  and the structural markers are anchored at the start of a reply: "Okay.
  42." was reprompted while "42." was not, and "Okay. I cannot access the
  network." was reprompted while the bare form was not.

  A lead-in is now stripped before the structural check, and what follows it
  is what gets read. A reply that IS a lead-in and nothing else is left
  exactly as the word-shaped rule found it.

- **A refusal or a question that also names a step is that step's
  announcement.** "I cannot check the port without reading the config"
  refuses AND announces the step, and the step is what the client is
  waiting for, so the soft final-answer markers no longer pre-empt an
  explicit promise.

- **The narration metric's reason label reads as it renders.** The help text
  said the label reads "empty" where it renders "unknown", and it now says
  the label is only meaningful for `outcome="failed"`.

  The counter-cases the corpus was missing are in
  `internal/proxy/executor/tool_narration_countercase_test.go`: a short
  answer with no delivery marker, a non-English answer, a lead-in-prefixed
  answer, and the announcement side that has to keep reprompting.

