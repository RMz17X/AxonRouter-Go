### tokensaver

- **A reader's tool result is no longer rewritten.** Only the tools spelled
  `read` and `view` were on the protected list, so an agent that spells the
  tool `read_file`, `readfile`, `read_file_v2` or `view_file` - the Cursor and
  Codex spelling, and upstream's own set (`open-sse/rtk/index.js`) - had its
  file contents run through the filters. A file whose body looked like
  `On branch main` came back rewritten by the git-status filter, and the next
  Edit's `old_string` no longer matched what the agent had read. Rewriting a
  reader's output is not a token saving; it is the difference between the file
  and a paraphrase of it. All six reader spellings are now protected.
- **`go test -json` output is now read as a test stream instead of as JSON
  noise.** The generic `json-output` filter claimed the event stream and kept
  only the lines naming a status, an error or a message, so the `run` events
  were dropped and the failure output survived only by accident. A dedicated
  filter parses the events and rebuilds a failure report: the header carries
  the counts, a failed package names its failing tests, and **every line of a
  failed test's output is kept verbatim**. Upstream caps a failure at five
  lines; this port keeps all of them, because the trace is what the model needs
  to fix the failure. A passing test's output is dropped, and a stream with
  nothing to summarise is left untouched.
- **Tool output is normalised before it is filtered**, the way upstream's proxy
  does (`open-sse/rtk/index.js`, `normalizeToolResult`): the ANSI CSI and OSC
  escapes a progress bar leaves behind are stripped, only the last segment of a
  carriage-return progress redraw is kept (that is the part that was ever
  displayed), and the trailing blanks of each line are trimmed. The
  normalisation runs only for a tool whose name is known and never for a
  reader, and a filter that saves nothing no longer discards it.
