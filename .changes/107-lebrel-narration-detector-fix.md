### Fixed
- **Lebrel narration detector no longer fires on a delivered answer.** The
  detector now matches positionally: the verb right after the promise frame
  must be the action ("I'll mention that the build passes" is an answer, not
  a promise), a gerund subject carrying its finding is left alone, and a
  promise followed by a delivery in the next sentence is not retried. The
  retry also no longer starts when the request's first-byte budget is
  already spent, and `tool_choice: "none"` declares no tools at all.
