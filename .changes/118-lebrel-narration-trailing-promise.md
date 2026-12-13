### Fixed
- **A delivered opener no longer shields a trailing promise, and the Lebrel
  narration lane now catches the promise that ends a reply.** A long analysis
  task on the Lebrel native lane
  (`lebrel/deepseek-v4.1-flash-uncensored`) ran 701 log lines and many tool
  calls on 2026-12-13 (production 1.10.150) and then died on

      The repo is large (~26k lines Go + ~10k lines Python in core paths).
      Let me survey the highest-risk areas before reading in depth.

  EXIT:0, no final report. The first sentence states a fact about the repo
  and the second one announces a step — but the narration detector from #114
  read only the HEAD of the reply, found no promise in it, and classified
  the whole reply as a delivery. The lane never reprompted, so the client
  received prose where a tool call was expected, and the agent read that
  prose as the final answer and ended the session.

  The bug was POSITIONAL and had two halves: the promise in the SECOND
  sentence was invisible to the rule, and the delivered opener shielded it,
  because both the delivery guard and the general rule were read over the
  head. The detector now also reads the reply's operative ENDING, so a reply
  that delivers AND ends with a promise to act is treated as the promise it
  is — the delivered opener does not shield the trailing promise.

  "Let me <verb>" and "Let us <verb>" are promise markers, and they are
  named rather than inferred: the ways a model can promise to ACT are an
  open set, but the ways it can SAY that one is about to act are these two.

  Both directions are pinned, because a change to this rule can easily break
  either one:

  - a reply that delivers and STOPS is never reprompted — it is the answer
    the client asked for, and reprompting it would spend a turn of the
    account's daily allowance and then throw that answer away;
  - a reply that delivers and then promises to act IS reprompted.

  The ending is read with the same care the head is read with, so the shapes
  that must stay answers stay answers: a trailing REPORT ("The config file
  names two providers. I'll report what I find") is talking, which is the
  work the client asked for; a trailing COURTESY ("The port is 3177. Let me
  know if you need more") names no step, so it does not make the reply a
  promise; and a CONTRASTIVE joint ("I will run the integration suite next,
  but that needs a database") says why the model is not going to run
  anything, so the promise before it is not operative. A courtesy closing on
  its own is still a dead reply — the model said nothing and made no call —
  and is still caught.

  The reprompt budget from #116 is unchanged: three reprompts per narrated
  turn, each escalating the instruction, every one of them a real upstream
  turn charged against the account's daily allowance, and the first-byte
  budget still checked before every attempt. The budget was NOT the cause of
  this session's death — the reprompt never fired, so it never spent one.
  The narration is counted on the existing `router_tool_narrations_total`
  metric as before, so the case is visible to an operator that alerts on it.
