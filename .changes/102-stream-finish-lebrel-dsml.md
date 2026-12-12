- Streaming Claude-to-OpenAI translation now always terminates with a
  finish_reason chunk: a terminal-looking upstream event whose translated
  finish chunk was dropped no longer closes the stream silently, and a bare
  [DONE] without a preceding finish_reason gets one synthesized.
- Lebrel native lane now supports tool calling: declared tools are folded
  into the prompt (same convention as DeepSeek web), DSML invokes in the
  answer are converted to OpenAI tool_calls with finish_reason
  "tool_calls" in both streaming and non-streaming replies, and raw DSML
  markup is stripped from content instead of leaking to clients.
