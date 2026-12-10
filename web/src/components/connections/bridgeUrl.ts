import type { ProviderConnection } from '../../api/client'

// Bridge URL helpers shared by the self-hosted bridge providers.
//
// The bridge providers (croli, lebrel) are identified by their bridge URL: the
// upstream is a process the operator runs, and the connection stores where it
// lives. The Edit Connection modal must be able to send one back — a mistyped
// URL or a moved bridge could otherwise only be fixed by deleting the
// connection and recreating it (losing priority, usage history and
// per-connection model locks).
//
// These helpers own the seed and the save decision so both are unit-tested,
// following the nodeFormSeed pattern — the modal itself only renders the field.

/** The stored bridge URL of a bridge connection, from either storage shape:
 * providerSpecificData.baseUrl (what the add modal writes) or a top-level
 * baseUrl (merged into providerSpecificData by normalizeConnection). */
export function bridgeUrlSeed(connection: ProviderConnection): string {
  const raw = connection.providerSpecificData?.baseUrl
  return typeof raw === 'string' ? raw.trim() : ''
}

/** The update payload for an edited bridge URL, or null when nothing
 * changed. An emptied field never clears the stored URL: a bridge
 * connection without a bridge URL cannot serve or discover, so a blank
 * edit keeps the previous value instead of silently breaking the row. */
export function bridgeUrlPayload(
  connection: ProviderConnection,
  bridgeUrl: string
): { providerSpecificData: { baseUrl: string } } | null {
  const next = bridgeUrl.trim()
  if (!next || next === bridgeUrlSeed(connection)) return null
  return { providerSpecificData: { baseUrl: next } }
}
