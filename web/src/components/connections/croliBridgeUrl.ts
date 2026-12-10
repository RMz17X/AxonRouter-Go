import type { ProviderConnection } from '../../api/client'
import { bridgeUrlPayload, bridgeUrlSeed } from './bridgeUrl'

// Bridge URL helpers for the Edit Connection modal (audit P5).
//
// A croli connection is identified by its bridge URL, but the edit modal
// never sent one: a mistyped URL or a moved bridge could only be fixed by
// deleting the connection and recreating it (losing priority, usage
// history and per-connection model locks). These helpers own the seed and
// the save decision so both are unit-tested, following the nodeFormSeed
// pattern — the modal itself only renders the field.
//
// The implementation is shared with the other bridge providers (lebrel) in
// bridgeUrl.ts; these names stay as the croli-facing API.

/** The stored bridge URL of a croli connection, from either storage shape:
 * providerSpecificData.baseUrl (what the add modal writes) or a top-level
 * baseUrl (merged into providerSpecificData by normalizeConnection). */
export function croliBridgeUrlSeed(connection: ProviderConnection): string {
  return bridgeUrlSeed(connection)
}

/** The update payload for an edited bridge URL, or null when nothing
 * changed. An emptied field never clears the stored URL: a croli
 * connection without a bridge URL cannot serve or discover, so a blank
 * edit keeps the previous value instead of silently breaking the row. */
export function croliBridgeUrlPayload(
  connection: ProviderConnection,
  bridgeUrl: string
): { providerSpecificData: { baseUrl: string } } | null {
  return bridgeUrlPayload(connection, bridgeUrl)
}
