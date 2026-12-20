/**
 * Period comparison helpers for the Usage page.
 *
 * The Usage page compares the selected period against the period immediately
 * before it: the KPI row shows the delta, and the breakdown table flags the
 * groups whose usage spiked. This module holds the arithmetic, so the same
 * rules are applied everywhere and can be tested without a browser.
 *
 * The anomaly thresholds below are the product's, not a tuning knob: a spike
 * is three times the previous period's tokens AND at least 100k tokens more,
 * and a group that had no usage at all before but burned a million tokens
 * counts as new rather than as a spike. They are deliberately absolute so a
 * quiet period cannot turn a small absolute change into an alarm.
 */

/** Anomaly severity of one breakdown group. */
export type AnomalySeverity = 'spike' | 'new' | null

/** A spike is at least this many times the previous period's tokens. */
export const SPIKE_MULTIPLIER = 3

/** ...and at least this many tokens more than the previous period. */
export const SPIKE_MIN_DELTA_TOKENS = 100_000

/** A group with no previous usage at all is "new" from this many tokens up. */
export const NEW_MIN_TOKENS = 1_000_000

/**
 * deltaPct returns the change from `previous` to `current`, in percent.
 *
 * It returns null when both are zero: there is no change to show, and a
 * "0%" would read as "no traffic", which is a different statement.
 *
 * When the previous period had nothing and the current one has something,
 * there is no percentage to compute — the ratio is unbounded. That case is
 * reported as the +Infinity marker, which formatDelta renders as "new".
 */
export function deltaPct(current: number, previous: number): number | null {
  if (previous === 0) {
    if (current === 0) return null
    return current > 0 ? Number.POSITIVE_INFINITY : Number.NEGATIVE_INFINITY
  }
  return ((current - previous) / previous) * 100
}

/**
 * formatDelta renders a delta as the arrow-and-percentage text the UI shows.
 *
 * An unbounded change (nothing before, something now) reads as "new" rather
 * than as an infinite percentage, which no one can interpret.
 */
export function formatDelta(delta: number | null): string {
  if (delta === null) return ''
  if (!Number.isFinite(delta)) {
    return delta > 0 ? '▲ new' : '▼ new'
  }
  const rounded = Math.round(delta * 10) / 10
  if (rounded === 0) return '0%'
  return `${rounded > 0 ? '▲' : '▼'} ${Math.abs(rounded).toFixed(1)}%`
}

/**
 * anomalyFor flags a breakdown group whose token usage spiked.
 *
 * A spike needs BOTH a ratio (at least three times the previous period) and
 * an absolute size (at least 100k more tokens): either alone is too weak to
 * call an abuse.
 *
 * A group with no previous usage at all has no baseline to be three times, so
 * it is reported as "new" once it crosses a million tokens. Below that it is
 * judged by the absolute rule alone — a group that had nothing before and now
 * burns a hundred thousand tokens is a spike, and one that burns less is not.
 */
export function anomalyFor(currentTokens: number, previousTokens: number): AnomalySeverity {
  if (previousTokens === 0) {
    if (currentTokens >= NEW_MIN_TOKENS) return 'new'
    return currentTokens >= SPIKE_MIN_DELTA_TOKENS ? 'spike' : null
  }
  if (currentTokens >= SPIKE_MULTIPLIER * previousTokens && currentTokens - previousTokens >= SPIKE_MIN_DELTA_TOKENS) {
    return 'spike'
  }
  return null
}
