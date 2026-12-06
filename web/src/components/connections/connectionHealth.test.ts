import { describe, expect, test } from 'bun:test'
import type { ProviderConnection } from '../../api/client'
import { matchesConnectionStatusFilter } from './connectionHealth'

function conn(overrides: Partial<ProviderConnection> = {}): ProviderConnection {
  return {
    id: 'conn-1',
    provider: 'minimax-code-global',
    authType: 'oauth',
    isActive: 1,
    createdAt: '2026-12-05T00:00:00Z',
    updatedAt: '2026-12-05T00:00:00Z',
    ...overrides,
  }
}

describe('matchesConnectionStatusFilter', () => {
  const now = Date.parse('2026-12-05T12:00:00Z')

  test('all accepts every state', () => {
    expect(matchesConnectionStatusFilter(conn({ isActive: 1 }), 'all', now)).toBe(true)
    expect(matchesConnectionStatusFilter(conn({ isActive: 0, effectiveStatus: 'disabled' }), 'all', now)).toBe(true)
  })

  test('ready matches active unlocked accounts only', () => {
    expect(matchesConnectionStatusFilter(conn({ effectiveStatus: 'active' }), 'ready', now)).toBe(true)
    expect(matchesConnectionStatusFilter(conn({ isActive: 0, effectiveStatus: 'disabled' }), 'ready', now)).toBe(false)
    expect(matchesConnectionStatusFilter(conn({ effectiveStatus: 'error' }), 'ready', now)).toBe(false)
    expect(
      matchesConnectionStatusFilter(
        conn({ effectiveStatus: 'active', rateLimitedUntil: '2026-12-05T12:10:00Z' }),
        'ready',
        now,
      ),
    ).toBe(false)
  })

  test('disabled matches disabled accounts only', () => {
    expect(matchesConnectionStatusFilter(conn({ isActive: 0, effectiveStatus: 'disabled' }), 'disabled', now)).toBe(
      true,
    )
    expect(matchesConnectionStatusFilter(conn({ effectiveStatus: 'active' }), 'disabled', now)).toBe(false)
    expect(
      matchesConnectionStatusFilter(
        conn({ isActive: 0, status: 'validation_required', effectiveStatus: 'disabled' }),
        'disabled',
        now,
      ),
    ).toBe(false)
  })
})
