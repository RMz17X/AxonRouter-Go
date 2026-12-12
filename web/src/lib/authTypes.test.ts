import { describe, expect, test } from 'bun:test'
import {
  AUTH_TYPE_KINDS,
  authTypeLabel,
  authTypeLabelFor,
  authTypeTitleFor,
  isSessionAuthType,
  normalizeAuthType,
  type AuthTypeKind,
} from './authTypes'

describe('normalizeAuthType', () => {
  test('maps every canonical kind onto itself', () => {
    const kinds: AuthTypeKind[] = ['oauth', 'sessions', 'apikey', 'free']
    for (const kind of kinds) {
      expect(normalizeAuthType(kind)).toBe(kind)
    }
    expect(AUTH_TYPE_KINDS).toEqual(kinds)
  })

  test('maps the legacy oauth spellings onto oauth', () => {
    for (const stored of ['oauth', 'oauth2', 'access_token', 'accesstoken', 'refresh_token', 'token_oauth']) {
      expect(normalizeAuthType(stored)).toBe('oauth')
    }
  })

  test('maps the legacy session spellings onto sessions', () => {
    for (const stored of [
      'sessions',
      'session',
      'cookie',
      'token',
      'session_token',
      'sessioncookie',
      'webcookie',
      'web_cookie',
      'browser',
    ]) {
      expect(normalizeAuthType(stored)).toBe('sessions')
    }
  })

  test('maps the legacy api-key spellings onto apikey', () => {
    for (const stored of ['apikey', 'api_key', 'key', 'bearer', 'api', 'compatible', 'custom']) {
      expect(normalizeAuthType(stored)).toBe('apikey')
    }
  })

  test('treats an empty or missing authType as free', () => {
    expect(normalizeAuthType('')).toBe('free')
    expect(normalizeAuthType('   ')).toBe('free')
    expect(normalizeAuthType(null)).toBe('free')
    expect(normalizeAuthType(undefined)).toBe('free')
    expect(normalizeAuthType('none')).toBe('free')
    expect(normalizeAuthType('empty')).toBe('free')
  })

  test('falls back to apikey for a spelling it has never seen', () => {
    expect(normalizeAuthType('quantum-entanglement')).toBe('apikey')
    expect(normalizeAuthType('SessionOfTheDay')).toBe('apikey')
  })

  test('ignores case and separator style', () => {
    expect(normalizeAuthType('OAuth')).toBe('oauth')
    expect(normalizeAuthType('API-KEY')).toBe('apikey')
    expect(normalizeAuthType('api key')).toBe('apikey')
    expect(normalizeAuthType('Web Cookie')).toBe('sessions')
    expect(normalizeAuthType('  sessions  ')).toBe('sessions')
  })
})

describe('authTypeLabel', () => {
  test('gives one label per kind', () => {
    expect(authTypeLabel('oauth')).toBe('OAuth')
    expect(authTypeLabel('sessions')).toBe('Session')
    expect(authTypeLabel('apikey')).toBe('API Key')
    expect(authTypeLabel('free')).toBe('Free')
  })

  test('labels a stored spelling by its kind', () => {
    expect(authTypeLabelFor('cookie')).toBe('Session')
    expect(authTypeLabelFor('token')).toBe('Session')
    expect(authTypeLabelFor('access_token')).toBe('OAuth')
    expect(authTypeLabelFor('api_key')).toBe('API Key')
    expect(authTypeLabelFor('')).toBe('Free')
  })
})

describe('isSessionAuthType', () => {
  test('is true for the session spellings', () => {
    for (const stored of ['sessions', 'session', 'cookie', 'token', 'webcookie', 'browser']) {
      expect(isSessionAuthType(stored)).toBe(true)
    }
  })

  test('is false for the other kinds', () => {
    for (const stored of ['oauth', 'oauth2', 'apikey', 'api_key', 'free', 'none', '']) {
      expect(isSessionAuthType(stored)).toBe(false)
    }
  })
})

describe('authTypeTitleFor', () => {
  test('names the row after the kind of credential it holds', () => {
    expect(authTypeTitleFor('oauth')).toBe('OAuth Account')
    expect(authTypeTitleFor('cookie')).toBe('Session Account')
    expect(authTypeTitleFor('token')).toBe('Session Account')
    expect(authTypeTitleFor('apikey')).toBe('API Key Slot')
    expect(authTypeTitleFor('none')).toBe('Free Access')
  })
})
