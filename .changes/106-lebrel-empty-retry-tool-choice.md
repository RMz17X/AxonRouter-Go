- The lebrel native lane's one-shot reprompt now covers the empty answer
  as well as the narration-only one, and it no longer overrides a client
  that asked for no tool call. An upstream answer that carries nothing at
  all — no content, no call — is now told to the model as the empty reply it
  is, instead of as a promise it never made, and a retry that answers in
  plain text is what the client receives rather than the empty first
  answer. A request whose tool_choice is "none" is left alone: the retry
  spends a turn of the account's daily allowance and pushes the model into
  a call the client explicitly refused.
