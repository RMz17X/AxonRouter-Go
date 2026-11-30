import { deepStrictEqual, strictEqual } from 'node:assert'
import { describe, test } from 'node:test'
import {
  PROVIDER_DETAIL_SECTIONS,
  providerDetailSectionElementId,
  providerDetailSectionFromElementId,
} from './providerDetailSections'

describe('provider detail sections', () => {
  test('maps all in-page sections to their stable deep-link ids', () => {
    deepStrictEqual(
      PROVIDER_DETAIL_SECTIONS.map(providerDetailSectionElementId),
      ['provider-details', 'provider-connections', 'provider-models'],
    )
  })

  test('recognizes section ids and ignores unrelated elements', () => {
    strictEqual(providerDetailSectionFromElementId('provider-connections'), 'connections')
    strictEqual(providerDetailSectionFromElementId('unrelated'), null)
  })
})
