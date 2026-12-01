<script lang="ts">
  // The provider header. One card: identity and presence on the left, the
  // actions that act on the whole provider on the right, and a stat band under
  // both. Everything here answers "what is this provider, is it serving, and
  // what can I do next" without repeating anything a section below owns.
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
    onToggleProvider: (targetActive: boolean) => void
    /** Primary action for the page: add the first (or another) account. */
    onAddConnection?: () => void
    /** Label for the primary action: compatible nodes add keys, OAuth adds accounts. */
    addLabel?: string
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
    onToggleProvider,
    onAddConnection,
    addLabel = 'Add connection',
  }: Props = $props()

  // One dot, one word: is this provider serving? The count sits beside it as a
  // fact, the dot is the verdict — the pair reads faster than either alone.
  let servingLabel = $derived(
    totalConnectionsCount === 0
      ? 'No connections'
      : isProviderAllDisabled || !isProviderActive
        ? 'Paused'
        : 'Serving',
  )
  let servingTone = $derived(
    totalConnectionsCount === 0
      ? 'bg-text-muted/40'
      : isProviderAllDisabled || !isProviderActive
        ? 'bg-amber-500'
        : 'bg-emerald-500',
  )

  let stats = $derived([
    { label: 'Connections', value: totalConnectionsCount, tone: 'text-text-main', icon: 'hub' },
    { label: 'Models', value: modelStats.total, tone: 'text-text-main', icon: 'smart_toy' },
    { label: 'Usable', value: modelStats.usable, tone: 'text-emerald-500', icon: 'check_circle' },
    {
      label: 'Flagged',
      value: modelStats.flagged,
      tone: modelStats.flagged > 0 ? 'text-amber-500' : 'text-text-main',
      icon: 'report',
    },
  ])
</script>

<header class="min-w-0">
  <div class="overflow-hidden rounded-brand-lg border border-border-subtle bg-surface shadow-[var(--shadow-soft)]">
    <!-- A 3px brand rail, not a wash: it marks the card as the page's identity
         block without tinting the text that has to stay readable. -->
    <div
      class="h-[3px] w-full"
      style="background: linear-gradient(90deg, {providerColor} 0%, {providerColor}66 40%, transparent 100%);"
    ></div>

    <div class="flex flex-col gap-4 p-4 sm:flex-row sm:items-start sm:justify-between sm:gap-6 sm:p-5">
      <div class="flex min-w-0 items-start gap-3.5">
        <div
          class="flex size-14 shrink-0 items-center justify-center rounded-brand-lg border border-border-subtle"
          style="background-color: {providerColor}12;"
        >
          <ProviderIcon id={providerId} {apiType} size="lg" class="border-transparent bg-transparent" />
        </div>

        <div class="min-w-0">
          <div class="flex flex-wrap items-baseline gap-x-2.5 gap-y-1">
            <h1 class="truncate text-2xl font-semibold tracking-tight">{providerName}</h1>
            <code class="rounded-sm bg-surface-2 px-1.5 py-0.5 font-mono text-[11px] text-text-muted">{providerId}</code>
            {#if providerWebsite}
              <a
                href={providerWebsite}
                target="_blank"
                rel="noopener noreferrer"
                class="inline-flex items-center gap-0.5 text-[11px] text-primary hover:underline"
              >
                {providerWebsiteLabel}
                <span class="material-symbols-outlined text-[13px]">open_in_new</span>
              </a>
            {/if}
          </div>

          <div class="mt-2 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <span class="inline-flex items-center gap-1.5 text-xs text-text-muted">
              <span class="size-1.5 rounded-full {servingTone}" aria-hidden="true"></span>
              {servingLabel}
            </span>
            {#if totalConnectionsCount > 0}
              <span class="text-text-subtle/60" aria-hidden="true">·</span>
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

      <div class="flex shrink-0 items-center gap-2 self-stretch sm:self-start">
        {#if onAddConnection}
          <button
            type="button"
            onclick={onAddConnection}
            class="inline-flex h-8 flex-1 items-center justify-center gap-1.5 whitespace-nowrap rounded-brand bg-brand-500 px-3 text-xs font-semibold text-white shadow-sm transition-all duration-150 hover:bg-brand-600 active:scale-[0.97] cursor-pointer sm:flex-none"
          >
            <span class="material-symbols-outlined text-[16px]">add</span>
            {addLabel}
          </button>
        {/if}
        {#if totalConnectionsCount > 0}
          <label
            class="flex h-8 shrink-0 cursor-pointer items-center gap-2 rounded-brand border border-border-subtle bg-surface-2/50 px-2.5"
            title={isProviderActive ? 'Disable every connection for this provider' : 'Enable this provider'}
          >
            <span class="text-[11px] font-medium {isProviderActive ? 'text-emerald-500' : 'text-text-muted'}">
              {isProviderActive ? 'On' : 'Off'}
            </span>
            <Toggle size="sm" checked={isProviderActive} onChange={onToggleProvider} title="Enable or disable this provider" />
          </label>
        {/if}
      </div>
    </div>

    <!-- Stat band: four facts, each with the glyph that names it. Values are
         tabular so the eye can compare them down the column on narrow screens. -->
    <div class="grid grid-cols-2 border-t border-border-subtle bg-surface-2/25 sm:grid-cols-4">
      {#each stats as stat, i (stat.label)}
        <div
          class="flex items-center gap-2.5 px-4 py-3 {i % 2 === 1 ? 'border-l border-border-subtle' : ''} {i < 2
            ? 'border-b border-border-subtle sm:border-b-0'
            : ''} {i === 2 ? 'sm:border-l sm:border-border-subtle' : ''}"
        >
          <span class="material-symbols-outlined text-[16px] text-text-subtle/70">{stat.icon}</span>
          <div class="min-w-0">
            <p class="text-[10px] font-semibold uppercase tracking-wide text-text-subtle">{stat.label}</p>
            <p class="text-lg font-semibold leading-tight tabular-nums {stat.tone}">{stat.value}</p>
          </div>
        </div>
      {/each}
    </div>
  </div>
</header>
