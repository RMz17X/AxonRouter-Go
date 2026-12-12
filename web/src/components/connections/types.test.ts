import { describe, expect, test } from 'bun:test'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { getIconPath, getProviderStats, providerAuthTypes } from './types'
import { parseProviderRegistry } from '../../lib/providers.registry-test'
import { __setProviderCatalogForTest } from '../../lib/providers'
import type { ProviderConnection } from '../../api/client'

// The catalog comes from the Go registry, the same source the server serves
// it from. It is injected here rather than left to another suite: the icon
// assertions below resolve an alias through the catalog, and a suite that
// ran alone would otherwise see an empty one.
__setProviderCatalogForTest(
  parseProviderRegistry(
    readFileSync(
      resolve(import.meta.dirname, '../../../../internal/providers/provider_registry.go'),
      'utf8'
    )
  )
)

function conn(overrides: Partial<ProviderConnection> = {}): ProviderConnection {
  return {
    id: 'conn-1',
    provider: 'antigravity',
    authType: 'oauth',
    isActive: 1,
    testStatus: 'active',
    lastError: null,
    createdAt: '2026-01-01T00:00:00Z',
    updatedAt: '2026-01-01T00:00:00Z',
    ...overrides,
  } as ProviderConnection
}

describe('providerAuthTypes', () => {
  test('counts a session connection rendered in the API key section', () => {
    // deepseek-web stores authType 'cookie' (its add modal derives it from the
    // catalog's webCookie category) while its card lives in the API Key
    // section. The comparison is on taxonomy KINDS, so the stored 'cookie'
    // normalizes to 'sessions' and the section's 'sessions' matches it.
    const types = providerAuthTypes({ authType: 'cookie', authModes: undefined }, ['apikey', 'sessions'])
    expect(types).toContain('sessions')

    const stats = getProviderStats(
      [conn({ provider: 'deepseek-web', authType: 'cookie', isActive: 1, testStatus: 'active' })],
      'deepseek-web',
      types
    )
    expect(stats.total).toBe(1)
    expect(stats.connected).toBe(1)
  })

  test('counts a session connection against a section list without a sessions kind', () => {
    // The web providers declare 'sessions' in the catalog, so the widening
    // adds it to whatever the section asks for.
    const types = providerAuthTypes({ authType: 'sessions', authModes: undefined }, ['apikey'])
    expect(types).toContain('sessions')

    const stats = getProviderStats(
      [conn({ provider: 'gemini-web', authType: 'sessions', isActive: 1, testStatus: 'active' })],
      'gemini-web',
      types
    )
    expect(stats.total).toBe(1)
  })

  test('never narrows the section list', () => {
    expect(providerAuthTypes(undefined, ['oauth'])).toEqual(['oauth'])
    expect(providerAuthTypes({ authType: 'apikey' }, ['oauth'])).toEqual(['oauth', 'apikey'])
  })

  test('normalizes the declared spellings instead of carrying them raw', () => {
    // 'api_key' and 'apikey' are the same kind, so the list holds one entry.
    expect(providerAuthTypes(undefined, ['apikey'])).toEqual(['apikey'])
    expect(providerAuthTypes({ authType: 'api_key' }, ['apikey'])).toEqual(['apikey'])
    expect(providerAuthTypes({ authType: 'cookie' }, ['apikey'])).toEqual(['apikey', 'sessions'])
  })
})


describe('getProviderStats', () => {
  test('counts a stored cookie row under the sessions kind', () => {
    const stats = getProviderStats(
      [conn({ provider: 'deepseek-web', authType: 'cookie', isActive: 1, testStatus: 'active' })],
      'deepseek-web',
      ['sessions']
    )
    expect(stats.total).toBe(1)
    expect(stats.connected).toBe(1)
  })

  test('counts a stored sessions row in an apikey + sessions section', () => {
    const stats = getProviderStats(
      [conn({ provider: 'gemini-web', authType: 'sessions', isActive: 1, testStatus: 'active' })],
      'gemini-web',
      ['apikey', 'sessions']
    )
    expect(stats.total).toBe(1)
    expect(stats.connected).toBe(1)
  })

  test('matches the summary bucket by kind, not by the raw spelling', () => {
    // The server buckets by the taxonomy kind; an old bucket spelled 'cookie'
    // has to be comparable with a section list that knows only the kinds.
    const summary = {
      'deepseek-web': {
        sessions: { total: 2, connected: 1, error: 0, allDisabled: false },
        cookie: { total: 3, connected: 3, error: 0, allDisabled: false },
      },
    }
    const stats = getProviderStats([], 'deepseek-web', ['sessions'], summary)
    expect(stats.total).toBe(5)
    expect(stats.connected).toBe(4)
  })

  test('counts active connection as connected even when soft lastError is present', () => {
    const list = [
      conn({ id: 'c1', testStatus: 'active', lastError: 'Model mimo-v2.5-free is not supported' }),
      conn({ id: 'c2', testStatus: 'active', lastError: null }),
    ]
    const stats = getProviderStats(list, 'antigravity')
    expect(stats.connected).toBe(2)
    expect(stats.errorCount).toBe(0)
  })

  test('counts failed or error status in errorCount', () => {
    const list = [
      conn({ id: 'c1', testStatus: 'error', lastError: 'Invalid API key' }),
      conn({ id: 'c2', testStatus: 'failed', lastError: 'Network timeout' }),
      conn({ id: 'c3', testStatus: 'active', lastError: null }),
    ]
    const stats = getProviderStats(list, 'antigravity')
    expect(stats.connected).toBe(1)
    expect(stats.errorCount).toBe(2)
  })

  test('counts inactive connections correctly', () => {
    const list = [
      conn({ id: 'c1', isActive: 0, testStatus: 'active' }),
      conn({ id: 'c2', isActive: 0, testStatus: 'active' }),
    ]
    const stats = getProviderStats(list, 'antigravity')
    expect(stats.allDisabled).toBe(true)
    expect(stats.connected).toBe(0)
    expect(stats.errorCount).toBe(0)
  })
})

describe('getIconPath', () => {
  test('resolves a catalog alias to the id its artwork is filed under', () => {
    expect(getIconPath('ag')).toBe('/providers/antigravity.png')
    expect(getIconPath('antigravity')).toBe('/providers/antigravity.png')
  })

  test('borrows another provider mark for an id that shares its brand', () => {
    // zai-search is a Go registry entry with no upstream counterpart, so
    // /providers/zai-search.png 404s; it resolves to GLM's mark instead.
    expect(getIconPath('zai-search')).toBe('/providers/glm.png')
    // zcode is a real catalog id that shares Z.ai's mark. It resolves through
    // the alias too, which is why no second copy of glm.png is committed: a
    // duplicate would never be requested and would silently drift.
    expect(getIconPath('zcode')).toBe('/providers/glm.png')
  })

  test('keeps the generic glyphs for compatible nodes and unknown ids', () => {
    expect(getIconPath('openai-compatible-chat-x')).toBe('/providers/oai-cc.png')
    expect(getIconPath('openai-compatible-chat-x', 'responses')).toBe('/providers/oai-r.png')
    expect(getIconPath('anthropic-compatible-x')).toBe('/providers/anthropic-m.png')
    expect(getIconPath('my-reverse-proxy')).toBe('/providers/oai-cc.png')
    expect(getIconPath(undefined)).toBe('/providers/oai-cc.png')
  })
})
