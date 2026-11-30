export const PROVIDER_DETAIL_SECTIONS = ['details', 'connections', 'models'] as const

export type ProviderDetailSection = (typeof PROVIDER_DETAIL_SECTIONS)[number]

const SECTION_ELEMENT_IDS: Record<ProviderDetailSection, string> = {
  details: 'provider-details',
  connections: 'provider-connections',
  models: 'provider-models',
}

export function providerDetailSectionElementId(section: ProviderDetailSection): string {
  return SECTION_ELEMENT_IDS[section]
}

export function providerDetailSectionFromElementId(id: string): ProviderDetailSection | null {
  return PROVIDER_DETAIL_SECTIONS.find(
    (section) => SECTION_ELEMENT_IDS[section] === id,
  ) ?? null
}
