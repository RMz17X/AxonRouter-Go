<script lang="ts">
  import { PauseCircle } from 'lucide-svelte'
  import type { ProviderConnection, ProviderNode } from '../../api/client'
  import Badge from '../../lib/ui/Badge.svelte'
  import Toggle from '../../lib/ui/Toggle.svelte'
  import ProviderAccountStatusStrip from './ProviderAccountStatusStrip.svelte'
  import type { ConnectionHealth } from './connectionHealth'
  import type { ProviderStats } from './types'
  import ProviderIcon from './ProviderIcon.svelte'

  interface Props {
    providerId: string
    providerName: string
    providerColor: string
    providerWebsite: string
    providerWebsiteLabel: string
    apiType?: ProviderNode['apiType']
    totalConnectionsCount: number
    paginatedConnections: ProviderConnection[]
    cachedStats: ProviderStats
    connectionHealthById: Map<string, ConnectionHealth>
    isProviderAllDisabled: boolean
    isProviderActive: boolean
    modelStats: { total: number; usable: number; flagged: number }
    onBack: () => void
    onToggleProvider: (targetActive: boolean) => void
  }

  let {
    providerId,
    providerName,
    providerColor,
    providerWebsite,
    providerWebsiteLabel,
    apiType,
    totalConnectionsCount,
    paginatedConnections,
    cachedStats,
    connectionHealthById,
    isProviderAllDisabled,
    isProviderActive,
    modelStats,
    onBack,
    onToggleProvider,
  }: Props = $props()
</script>

<header class="min-w-0">
  <button
    type="button"
    onclick={onBack}
    class="mb-3 inline-flex items-center gap-1 text-sm text-text-muted transition-colors hover:text-primary cursor-pointer"
  >
    <span class="material-symbols-outlined text-lg">arrow_back</span>
    Back to Providers
  </button>

  <div class="overflow-hidden rounded-brand-lg border border-border-subtle bg-surface shadow-[var(--shadow-soft)]">
    <div class="flex flex-col gap-4 p-4 sm:flex-row sm:items-center sm:justify-between sm:p-5">
      <div class="flex min-w-0 items-center gap-3 sm:gap-4">
        <div
          class="flex size-14 shrink-0 items-center justify-center rounded-brand-lg"
          style="background-color: {providerColor}15;"
        >
          <ProviderIcon id={providerId} {apiType} size="lg" class="border-transparent bg-transparent" />
        </div>
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
            <h1 class="truncate text-2xl font-semibold tracking-tight sm:text-3xl">{providerName}</h1>
            {#if providerWebsite}
              <a
                href={providerWebsite}
                target="_blank"
                rel="noopener noreferrer"
                class="inline-flex items-center gap-1 text-xs text-primary hover:underline"
              >
                <span class="material-symbols-outlined text-sm">open_in_new</span>
                {providerWebsiteLabel}
              </a>
            {/if}
          </div>
          <div class="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <span class="inline-flex items-center gap-1.5 rounded-sm bg-surface-2 px-2 py-0.5 text-xs text-text-muted">
              <span class="material-symbols-outlined text-[14px]">hub</span>
              {totalConnectionsCount} connection{totalConnectionsCount === 1 ? '' : 's'}
            </span>
            {#if totalConnectionsCount > 0}
              <ProviderAccountStatusStrip
                connections={paginatedConnections}
                stats={cachedStats}
                healthById={connectionHealthById}
                showCount={false}
              />
            {/if}
            {#if isProviderAllDisabled}
              <Badge variant="default" size="sm">
                <span class="flex items-center gap-1">
                  <PauseCircle class="w-3 h-3" />
                  Disabled
                </span>
              </Badge>
            {/if}
          </div>
        </div>
      </div>

      {#if totalConnectionsCount > 0}
        <label class="flex shrink-0 cursor-pointer items-center gap-2 self-start rounded-brand border border-border-subtle bg-surface-2/50 px-3 py-2 sm:self-center">
          <span class="text-xs font-medium {isProviderActive ? 'text-emerald-500' : 'text-text-muted'}">
            {isProviderActive ? 'Enabled' : 'Disabled'}
          </span>
          <Toggle
            size="sm"
            checked={isProviderActive}
            onChange={onToggleProvider}
            title={isProviderActive ? 'Disable all connections for this provider' : 'Enable all connections for this provider'}
          />
        </label>
      {/if}
    </div>

    <div class="grid grid-cols-2 border-t border-border-subtle sm:grid-cols-4">
      <div class="border-b border-r border-border-subtle px-4 py-3 sm:border-b-0">
        <p class="text-[10px] font-semibold uppercase tracking-wide text-text-subtle">Connections</p>
        <p class="mt-0.5 text-lg font-semibold tabular-nums text-text-main">{totalConnectionsCount}</p>
      </div>
      <div class="border-b border-border-subtle px-4 py-3 sm:border-b-0 sm:border-r">
        <p class="text-[10px] font-semibold uppercase tracking-wide text-text-subtle">Models</p>
        <p class="mt-0.5 text-lg font-semibold tabular-nums text-text-main">{modelStats.total}</p>
      </div>
      <div class="border-r border-border-subtle px-4 py-3">
        <p class="text-[10px] font-semibold uppercase tracking-wide text-text-subtle">Usable</p>
        <p class="mt-0.5 text-lg font-semibold tabular-nums text-emerald-500">{modelStats.usable}</p>
      </div>
      <div class="px-4 py-3">
        <p class="text-[10px] font-semibold uppercase tracking-wide text-text-subtle">Flagged</p>
        <p class="mt-0.5 text-lg font-semibold tabular-nums {modelStats.flagged > 0 ? 'text-amber-500' : 'text-text-main'}">{modelStats.flagged}</p>
      </div>
    </div>
  </div>
</header>
