<script lang="ts">
  import { Search, X } from 'lucide-svelte'
  import Button from '../../lib/ui/Button.svelte'

  interface Props {
    searchQuery: string
    isReconciling?: boolean
    reconcileNote?: string
    onCreateClick: () => void
    onReconcile: () => void
  }

  let {
    searchQuery = $bindable(''),
    isReconciling = false,
    reconcileNote = '',
    onCreateClick,
    onReconcile,
  }: Props = $props()
</script>

<div class="flex flex-col gap-3">
  <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
    <div class="min-w-0">
      <p class="text-sm text-text-muted">
        Group models under one name and route with
        <span class="font-medium text-text-main" title="Tries models in order (next on failure)">Fallback</span>,
        <span class="font-medium text-text-main" title="Rotates models across requests to spread load">Round Robin</span>,
        <span class="font-medium text-text-main" title="Routes easy vs hard prompts using System One">Smart Router</span>, or
        <span class="font-medium text-text-main" title="Queries panel models in parallel and fuses with a judge (N+1 calls)">Fusion</span>.
      </p>
    </div>

    <div class="flex flex-wrap items-center gap-2 shrink-0" role="group" aria-label="Combo actions">
      <div class="relative w-full sm:w-56">
        <Search class="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-text-muted" />
        <input
          type="text"
          bind:value={searchQuery}
          placeholder="Search combos…"
          aria-label="Search combos"
          class="w-full rounded-brand border border-transparent bg-surface-2 py-1.5 pl-9 pr-8 text-sm text-text-main transition-all duration-150 ease-out placeholder-text-muted/70 focus:border-brand-500/40 focus:outline-none focus:ring-2 focus:ring-brand-500/30"
        />
        {#if searchQuery}
          <button
            type="button"
            onclick={() => (searchQuery = '')}
            aria-label="Clear search"
            class="absolute right-2 top-1/2 -translate-y-1/2 rounded p-0.5 text-text-muted transition-colors hover:text-text-main"
          >
            <X class="h-3.5 w-3.5" />
          </button>
        {/if}
      </div>

      <Button onclick={onReconcile} variant="ghost" size="sm" loading={isReconciling} class="whitespace-nowrap">
        Reconcile rules
      </Button>

      <Button icon="add" size="sm" onclick={onCreateClick} class="whitespace-nowrap">
        Create Combo
      </Button>
    </div>
  </div>

  {#if reconcileNote}
    <p class="text-[11px] text-text-muted text-right">{reconcileNote}</p>
  {/if}
</div>
