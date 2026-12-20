/**
 * The Account dimension's provider column.
 *
 * "Usage by Account" groups the provider ACCOUNTS (the connections), and an
 * account is not always an API key — OAuth accounts exist too — so the row
 * states the account's name and the PROVIDER it belongs to, side by side, in
 * its own column. The rule lives outside the component so it can be tested
 * directly.
 */

export interface AccountLeafLike {
  provider?: string
}

/**
 * The provider an account group is labelled with.
 *
 * An account belongs to one provider, so the first leaf that names one wins.
 * A group whose leaves name no provider renders as the em dash the table
 * shows for an unknown value.
 */
export function accountGroupProvider(leaves: readonly AccountLeafLike[]): string {
  for (const leaf of leaves) {
    const provider = (leaf.provider ?? '').trim()
    if (provider) return provider
  }
  return ''
}
