### feat(usage): the Usage page compares the selected period against the one before it
The Usage page showed totals only, so a leaked AxonRouter key or a runaway
account was visible only as a number that happened to be large — nothing said
whether it was large compared to yesterday.
`GET /api/usage/stats` now takes `?compare=previous` and answers with an
optional `previous` object next to the current totals: the same fields
(totalRequests, totalErrors, totalPromptTokens, totalCompletionTokens,
totalCachedTokens, totalCost) and the same breakdown maps, aggregated over the
period immediately before the selected one. `today` compares against yesterday's
same elapsed span, `24h` and `<n>h` against the `<n>h` before, and `<n>d`
against the `<n>` daily rollup rows before the current ones. The unbounded
`all` period has no predecessor and carries no comparison.
The parameter is optional, so a caller that does not ask for one gets exactly
the response it always got — the field is absent, not empty.
The dashboard uses it in two places:
- The KPI row gains a delta against the previous period on every card
  (requests, input, cached, output and cost), with a "vs previous" caption.
  Cost going up is flagged as a problem; token counts stay neutral, because
  more tokens is often just more work.
- The breakdown table groups the previous period's rows by the same rule as
  the current ones, so the group totals carry their own delta, and a group
  whose usage spiked is marked with a badge: **spike** (three times the
  previous period's tokens and at least 100k tokens more) or **new** (no usage
  before, and a million tokens now). The thresholds are absolute, so a quiet
  period cannot turn a small change into an alarm.
