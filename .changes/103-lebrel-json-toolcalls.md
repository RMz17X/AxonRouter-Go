- Lebrel tool-call recovery now covers the JSON-object dialect the live
  model actually emits, not only DSML invokes. A probe against production
  showed the answer arriving as {"name":"bash","arguments":{...}} plain
  content with finish_reason stop, so agentic clients still ended the
  turn. Both dialects now convert to OpenAI tool_calls and the raw call
  text is stripped from prose.
