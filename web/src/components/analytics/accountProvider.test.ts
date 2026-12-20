import { describe, expect, it } from 'bun:test'
import { accountGroupProvider } from './accountProvider'

describe('accountGroupProvider', () => {
  it('names the provider of the account group', () => {
    expect(accountGroupProvider([{ provider: 'openai' }])).toBe('openai')
  })

  it('takes the first leaf that names a provider', () => {
    expect(accountGroupProvider([{ provider: '' }, { provider: 'anthropic' }, { provider: 'openai' }])).toBe(
      'anthropic'
    )
  })

  it('trims the provider value', () => {
    expect(accountGroupProvider([{ provider: '  openai  ' }])).toBe('openai')
  })

  it('returns an empty value when no leaf names a provider', () => {
    expect(accountGroupProvider([{}, { provider: '' }])).toBe('')
    expect(accountGroupProvider([])).toBe('')
  })
})
