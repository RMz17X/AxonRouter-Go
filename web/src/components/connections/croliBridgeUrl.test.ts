import { describe, expect, test } from 'bun:test'
import { croliBridgeUrlPayload, croliBridgeUrlSeed } from './croliBridgeUrl'
import type { ProviderConnection } from '../../api/client'

function conn(overrides: Partial<ProviderConnection> = {}): ProviderConnection {
  return {
    id: 'conn-1',
    provider: 'croli',
    authType: 'apikey',
    name: 'Croli Bridge',
    email: null,
    priority: 1,
    isActive: 1,
    data: '{"apiKey":"k","providerSpecificData":{"baseUrl":"http://127.0.0.1:8088"}}',
    createdAt: '',
    updatedAt: '',
    providerSpecificData: { baseUrl: 'http://127.0.0.1:8088' },
    ...overrides,
  } as ProviderConnection
}

describe('croliBridgeUrlSeed', () => {
  test('seeds the stored bridge URL', () => {
    expect(croliBridgeUrlSeed(conn())).toBe('http://127.0.0.1:8088')
  })

  test('a connection without a stored URL opens blank rather than guessed', () => {
    expect(croliBridgeUrlSeed(conn({ providerSpecificData: {} }))).toBe('')
    expect(croliBridgeUrlSeed(conn({ providerSpecificData: undefined }))).toBe('')
  })

  test('a non-string baseUrl opens blank', () => {
    expect(
      croliBridgeUrlSeed(conn({ providerSpecificData: { baseUrl: 8088 } }))
    ).toBe('')
  })
})

describe('croliBridgeUrlPayload', () => {
  test('an unchanged URL sends nothing', () => {
    expect(croliBridgeUrlPayload(conn(), 'http://127.0.0.1:8088')).toBeNull()
  })

  test('a changed URL is sent through providerSpecificData', () => {
    expect(croliBridgeUrlPayload(conn(), 'http://127.0.0.1:9090')).toEqual({
      providerSpecificData: { baseUrl: 'http://127.0.0.1:9090' },
    })
  })

  test('whitespace-only edits send nothing and never clear the stored URL', () => {
    expect(croliBridgeUrlPayload(conn(), '   ')).toBeNull()
    expect(croliBridgeUrlPayload(conn(), '')).toBeNull()
  })

  test('a first-ever URL on a row that had none is sent', () => {
    const bare = conn({ providerSpecificData: {} })
    expect(croliBridgeUrlPayload(bare, 'http://127.0.0.1:8088')).toEqual({
      providerSpecificData: { baseUrl: 'http://127.0.0.1:8088' },
    })
  })

  test('surrounding whitespace is trimmed before comparing and sending', () => {
    expect(croliBridgeUrlPayload(conn(), '  http://127.0.0.1:8088  ')).toBeNull()
    expect(croliBridgeUrlPayload(conn(), '  http://127.0.0.1:9090  ')).toEqual({
      providerSpecificData: { baseUrl: 'http://127.0.0.1:9090' },
    })
  })
})
