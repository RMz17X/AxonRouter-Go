- The lebrel native lane reprompts a narration-only answer once. A tool-
  declared request whose answer carries no call but reads as a promise
  ("I'll start by orienting myself…") now gets a second upstream turn with
  the same conversation and a firm instruction to emit the call, and the
  call from that turn is what the client receives. The retry is one turn,
  only when tools were declared, and it is counted against the account's
  daily allowance because it is a real upstream turn. A final answer, a
  request without tools, and a retry that narrates again are all left
  alone: the client keeps the original answer.
