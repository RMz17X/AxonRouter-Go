<script lang="ts">
  // AxonRouter Overview KPI row: exactly Axon's five cards. AxonRouter-Go's old
  // six-card row carried a separate Success Rate card; Axon folds the failure
  // count into the Requests card's note instead, so that card is gone here.
  import { fmtCost, fmtCostApprox, fmtNumberUS, formatTokensID } from '../../lib/axonFormat'
  import { deltaPct, formatDelta } from './compare'
  import { type StatsData } from './types'

  let { stats = {} }: { stats?: StatsData } = $props()

  let totalRequests = $derived(stats.totalRequests ?? 0)
  let totalErrors = $derived(stats.totalErrors ?? 0)
  let prompt = $derived(stats.totalPromptTokens ?? 0)
  let cached = $derived(stats.totalCachedTokens ?? 0)
  let completion = $derived(stats.totalCompletionTokens ?? 0)
  let totalCost = $derived(stats.totalCost ?? 0)

  // The period before the selected one. The server sends it only when the
  // caller asked for the comparison, so it is absent for the `all` period and
  // for any request that did not ask — and then no card shows a delta.
  let previous = $derived(stats.previous)
  let hasPrevious = $derived(!!previous)

  let nonCached = $derived(Math.max(0, prompt - cached))
  let inputNote = $derived(
    nonCached === 0 && cached > 0 ? 'All cached' : `${formatTokensID(nonCached)} direct`
  )
  let cacheHitPct = $derived(prompt > 0 ? (cached / prompt) * 100 : 0)
  let outputPct = $derived(prompt + completion > 0 ? (completion / (prompt + completion)) * 100 : 0)

  // A delta is a number, a direction and a tone. Cost and failures going up
  // are the ones an operator has to look at; token counts are neutral, because
  // more tokens is often just more work.
  interface Delta {
    text: string
    tone: 'danger' | 'success' | 'muted'
  }

  function deltaOf(current: number, before: number, risingIsBad: boolean): Delta | null {
    if (!hasPrevious) return null
    const pct = deltaPct(current, before)
    if (pct === null) return null
    const text = formatDelta(pct)
    if (!text) return null
    if (pct === 0) return { text, tone: 'muted' }
    const up = pct > 0
    if (risingIsBad) return { text, tone: up ? 'danger' : 'success' }
    return { text, tone: 'muted' }
  }

  let requestsDelta = $derived(deltaOf(totalRequests, previous?.totalRequests ?? 0, false))
  // The Requests card is also the errors card: Axon folds the failure count
  // into this card's note, so the failures get their own delta here — and
  // failures rising is the one that is worth a warning color.
  let errorsDelta = $derived(deltaOf(totalErrors, previous?.totalErrors ?? 0, true))
  let inputDelta = $derived(deltaOf(prompt, previous?.totalPromptTokens ?? 0, false))
  let cachedDelta = $derived(deltaOf(cached, previous?.totalCachedTokens ?? 0, false))
  let outputDelta = $derived(deltaOf(completion, previous?.totalCompletionTokens ?? 0, false))
  let costDelta = $derived(deltaOf(totalCost, previous?.totalCost ?? 0, true))

  // Axon splits the estimated cost by token share: input tokens own the
  // prompt fraction of the bill, output tokens own the rest. With no tokens
  // there is no share to allocate, so both sides read $0.00.
  let costSplit = $derived.by(() => {
    const totalTokens = prompt + completion
    if (totalTokens <= 0) return { inCost: 0, outCost: 0 }
    const inCost = totalCost * (prompt / totalTokens)
    return { inCost, outCost: totalCost - inCost }
  })
</script>

<div class="grid min-w-0 grid-cols-2 gap-3 sm:gap-4 lg:grid-cols-5">
  <div class="bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-soft)] flex min-w-0 flex-col gap-1 px-4 py-3">
    <span class="text-text-muted text-sm uppercase font-semibold">Requests</span>
    <span class="truncate text-2xl font-bold text-text-main" title={fmtNumberUS(totalRequests)}>{fmtNumberUS(totalRequests)}</span>
    <span class="text-[10px] text-text-muted truncate">{fmtNumberUS(totalErrors)} failed</span>
    {#if requestsDelta}
      <span class="text-[10px] truncate {requestsDelta.tone === 'danger' ? 'text-danger' : requestsDelta.tone === 'success' ? 'text-success' : 'text-text-muted'}">
        {requestsDelta.text} vs previous
      </span>
    {/if}
    {#if errorsDelta}
      <span class="text-[10px] truncate {errorsDelta.tone === 'danger' ? 'text-danger' : errorsDelta.tone === 'success' ? 'text-success' : 'text-text-muted'}">
        {errorsDelta.text} failures vs previous
      </span>
    {/if}
  </div>
  <div class="bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-soft)] flex min-w-0 flex-col gap-1 px-4 py-3">
    <span class="text-text-muted text-sm uppercase font-semibold">Input Tokens</span>
    <span class="truncate text-2xl font-bold text-primary" title={formatTokensID(prompt)}>{formatTokensID(prompt)}</span>
    <span class="text-[10px] text-text-muted truncate">{inputNote}</span>
    {#if inputDelta}
      <span class="text-[10px] text-text-muted truncate">{inputDelta.text} vs previous</span>
    {/if}
  </div>
  <div class="bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-soft)] flex min-w-0 flex-col gap-1 px-4 py-3">
    <span class="text-text-muted text-sm uppercase font-semibold">Cached Tokens</span>
    <span class="truncate text-2xl font-bold text-cyan-400" title={formatTokensID(cached)}>{formatTokensID(cached)}</span>
    <span class="text-[10px] text-text-muted truncate">{cacheHitPct.toFixed(1)}% cache hit</span>
    {#if cachedDelta}
      <span class="text-[10px] text-text-muted truncate">{cachedDelta.text} vs previous</span>
    {/if}
  </div>
  <div class="bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-soft)] flex min-w-0 flex-col gap-1 px-4 py-3">
    <span class="text-text-muted text-sm uppercase font-semibold">Output Tokens</span>
    <span class="truncate text-2xl font-bold text-emerald-400" title={formatTokensID(completion)}>{formatTokensID(completion)}</span>
    <span class="text-[10px] text-text-muted truncate">{outputPct.toFixed(1)}% output</span>
    {#if outputDelta}
      <span class="text-[10px] text-text-muted truncate">{outputDelta.text} vs previous</span>
    {/if}
  </div>
  <div class="bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-soft)] flex min-w-0 flex-col gap-1 px-4 py-3">
    <span class="text-text-muted text-sm uppercase font-semibold">Estimated Cost</span>
    <span class="truncate text-2xl font-bold text-amber-400" title={fmtCostApprox(totalCost)}>{fmtCostApprox(totalCost)}</span>
    <!-- Axon links this note to a pricing settings page ("Rates").
         AxonRouter-Go has no pricing page, so the link is deliberately omitted:
         a link to nowhere would be a dead control. -->
    <span class="text-[10px] text-text-muted truncate">In {fmtCost(costSplit.inCost)} · Out {fmtCost(costSplit.outCost)}</span>
    {#if costDelta}
      <span class="text-[10px] truncate {costDelta.tone === 'danger' ? 'text-danger' : costDelta.tone === 'success' ? 'text-success' : 'text-text-muted'}">
        {costDelta.text} vs previous
      </span>
    {/if}
  </div>
</div>
