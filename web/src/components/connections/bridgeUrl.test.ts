import { describe, expect, test } from 'bun:test'
import { bridgeUrlPayload, bridgeUrlSeed } from './bridgeUrl'
import type { ProviderConnection } from '../../api/client'

// The bridge providers (croli, lebrel) are identified by their bridge URL:
// the upstream is a process the operator runs. These helpers own the seed and
// the save decision for that field, so both are unit-tested — the modal only
// renders the field.
function conn(overrides: Partial<ProviderConnection> = {}): ProviderConnection {
  return {
    id: 'conn-1',
    provider: 'lebrel',
    authType: 'apikey',
    name: 'Lebrel Bridge',
    email: null,
    priority: 1,
    isActive: 1,
    data: '{"apiKey":"k","providerSpecificData":{"baseUrl":"http://127.0.0.1:8897"}}',
    createdAt: '',
    updatedAt: '',
    providerSpecificData: { baseUrl: 'http://127.0.0.1:8897' },
    ...overrides,
  } as ProviderConnection
}

describe('bridgeUrlSeed', () => {
  test('seeds the stored bridge URL', () => {
    expect(bridgeUrlSeed(conn())).toBe('http://127.0.0.1:8897')
  })
  test('a connection without a stored URL opens blank rather than guessed', () => {
    expect(bridgeUrlSeed(conn({ providerSpecificData: {} }))).toBe('')
    expect(bridgeUrlSeed(conn({ providerSpecificData: undefined }))).toBe('')
  })
  test('a non-string baseUrl opens blank', () => {
    expect(bridgeUrlSeed(conn({ providerSpecificData: { baseUrl: 8897 } }))).toBe('')
  })
})

describe('bridgeUrlPayload', () => {
  test('an unchanged URL sends nothing', () => {
    expect(bridgeUrlPayload(conn(), 'http://127.0.0.1:8897')).toBeNull()
  })
  test('a changed URL is sent through providerSpecificData', () => {
    expect(bridgeUrlPayload(conn(), 'http://127.0.0.1:9999')).toEqual({
      providerSpecificData: { baseUrl: 'http://127.0.0.1:9999' },
    })
  })
  test('whitespace-only edits send nothing and never clear the stored URL', () => {
    expect(bridgeUrlPayload(conn(), '   ')).toBeNull()
    expect(bridgeUrlPayload(conn(), '')).toBeNull()
  })
  test('a first-ever URL on a row that had none is sent', () => {
    const bare = conn({ providerSpecificData: {} })
    expect(bridgeUrlPayload(bare, 'http://127.0.0.1:8897')).toEqual({
      providerSpecificData: { baseUrl: 'http://127.0.0.1:8897' },
    })
  })
  test('surrounding whitespace is trimmed before comparing and sending', () => {
    expect(bridgeUrlPayload(conn(), '  http://127.0.0.1:8897  ')).toBeNull()
    expect(bridgeUrlPayload(conn(), '  http://127.0.0.1:9999  ')).toEqual({
      providerSpecificData: { baseUrl: 'http://127.0.0.1:9999' },
    })
  })
})
