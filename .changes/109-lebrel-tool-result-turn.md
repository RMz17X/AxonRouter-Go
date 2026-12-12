### lebrel

- **A tool-result turn no longer ends the agent session.** The native lane
  folded the conversation onto the upstream's prompt, but it folded an
  assistant turn that made a tool call into an EMPTY user message — the
  upstream never saw the call — and it passed the tool result through as an
  ordinary turn with no label. lebrel.ai refuses a request that carries an
  empty message: the turn answered HTTP 400 `agent_request_failed`
  ("Agent request could not be completed"), so the first turn worked and the
  turn that carried the tool result did not, and the client's session ended
  there. Measured live against lebrel.ai on 2026-12-13: an empty user turn
  fails the request whatever else it carries, and a whitespace-only turn
  fails it the same way.

  The upstream has no tools parameter and no tool role, so a call and its
  result can only travel as prompt text. Both are now folded into the
  convention the tool prompt already teaches: the call reads back as
  "[called <name> with <arguments>]" and the result as "Tool result
  (<name>) <text>", with the tool named from the call the model made, so a
  result that arrives without a `name` is still labelled with the tool that
  produced it. A message whose text is empty is dropped rather than sent,
  because the upstream refuses the whole request over one. The spelling
  lives in one place now (`internal/toolconv`), shared with the deepseek-web
  lane, so the two lanes cannot drift apart and teach a model two different
  readings of the same line.
