import { describe, expect, it } from 'bun:test'
import { anomalyFor, deltaPct, formatDelta } from './compare'

describe('deltaPct', () => {
  it('reports the change in percent', () => {
    expect(deltaPct(150, 100)).toBe(50)
    expect(deltaPct(50, 100)).toBe(-50)
    expect(deltaPct(100, 100)).toBe(0)
  })
  it('reports nothing when both periods are empty', () => {
    expect(deltaPct(0, 0)).toBeNull()
  })
  it('marks an unbounded change when the previous period was empty', () => {
    expect(deltaPct(10, 0)).toBe(Number.POSITIVE_INFINITY)
  })
})

describe('formatDelta', () => {
  it('renders an upward change with an up triangle', () => {
    expect(formatDelta(deltaPct(150, 100))).toBe('▲ 50.0%')
  })
  it('renders a downward change with a down triangle', () => {
    expect(formatDelta(deltaPct(50, 100))).toBe('▼ 50.0%')
  })
  it('renders no change as a plain zero', () => {
    expect(formatDelta(deltaPct(100, 100))).toBe('0%')
  })
  it('renders nothing when there is no change to show', () => {
    expect(formatDelta(deltaPct(0, 0))).toBe('')
  })
  it('renders an unbounded change as new', () => {
    expect(formatDelta(deltaPct(10, 0))).toBe('▲ new')
  })
  it('rounds to one decimal', () => {
    expect(formatDelta(deltaPct(1000, 999))).toBe('▲ 0.1%')
  })
})

describe('anomalyFor', () => {
  it('flags a spike at three times the previous period', () => {
    expect(anomalyFor(300_000, 100_000)).toBe('spike')
  })
  it('flags a spike at the absolute threshold', () => {
    expect(anomalyFor(100_000, 0)).toBe('spike')
  })
  it('does not flag a spike below the absolute threshold', () => {
    expect(anomalyFor(99_999, 0)).toBeNull()
  })
  it('does not flag a spike that misses the absolute threshold', () => {
    expect(anomalyFor(200_000, 100_000)).toBeNull()
  })
  it('does not flag a spike below the ratio threshold', () => {
    expect(anomalyFor(299_999, 100_000)).toBeNull()
  })
  it('flags a new group that had no usage before', () => {
    expect(anomalyFor(1_000_000, 0)).toBe('new')
  })
  it('does not flag a new group below the threshold', () => {
    expect(anomalyFor(999_999, 0)).toBe('spike')
  })
  it('does not flag a group whose usage did not change', () => {
    expect(anomalyFor(100_000, 100_000)).toBeNull()
  })
  it('does not flag a group whose usage fell', () => {
    expect(anomalyFor(1_000, 100_000)).toBeNull()
  })
})
