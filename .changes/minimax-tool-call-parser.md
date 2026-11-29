### fix(minimax): parse leaked MiniMax XML/delimiter tool calls into structured tool_calls

- Added `MiniMaxToolStreamFilter` and `FilterMiniMaxOpenAIJSON` in `internal/translator/minimax_tool_filter.go` to intercept MiniMax raw tool-call markup (`]<]minimax[>[<tool_call>`, `<minimax:tool_call>`, `<tool_call><invoke ...>`) across streaming SSE chunks and non-streaming JSON responses.
- Wired the filter into `ForwardOpenAI` (`internal/proxy/executor/openai.go`) for MiniMax requests declaring `tools`, converting leaked `<invoke>` blocks into structured `tool_calls` and rewriting `finish_reason` from `stop` to `tool_calls`.
