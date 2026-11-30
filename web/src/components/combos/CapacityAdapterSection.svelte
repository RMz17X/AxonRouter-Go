<script lang="ts">
  import { ArrowDown, ArrowUp, Brain, Eye, X } from 'lucide-svelte'
  import Button from '../../lib/ui/Button.svelte'
  import Card from '../../lib/ui/Card.svelte'
  import Toggle from '../../lib/ui/Toggle.svelte'
  import type { CapacityAdapterState } from './types'
  import { getModelCaps } from '../../lib/models'

  interface Props {
    capacityAdapter: CapacityAdapterState
    onSaveAdapter: (next: CapacityAdapterState) => void
    onOpenModelPicker: (target: 'vision' | 'audio') => void
  }

  let {
    capacityAdapter,
    onSaveAdapter,
    onOpenModelPicker,
  }: Props = $props()

  let expandedByType = $state<Record<'vision' | 'audioInput', boolean>>({
    vision: false,
    audioInput: false,
  })

  const ADAPTER_CONFIGS = [
    {
      type: 'vision' as const,
      pickerTarget: 'vision' as const,
      icon: 'visibility',
      title: 'Vision',
      subtitle: '— images (png, jpg, webp, …)',
      addTitle: 'Add Vision model',
      showCaps: true,
    },
    {
      type: 'audioInput' as const,
      pickerTarget: 'audio' as const,
      icon: 'graphic_eq',
      title: 'Audio',
      subtitle: '— audio input',
      addTitle: 'Add Audio model',
      showCaps: false,
    },
  ]

  function toggleAdapter(type: 'vision' | 'audioInput', enabled: boolean) {
    onSaveAdapter({
      ...capacityAdapter,
      [type]: { ...capacityAdapter[type], enabled },
    })
  }

  function toggleAdapterRoundRobin(type: 'vision' | 'audioInput', roundRobin: boolean) {
    onSaveAdapter({
      ...capacityAdapter,
      [type]: { ...capacityAdapter[type], roundRobin },
    })
  }

  function moveAdapterModel(type: 'vision' | 'audioInput', index: number, delta: number) {
    const arr = [...capacityAdapter[type].models]
    const target = index + delta
    if (target < 0 || target >= arr.length) return
    const temp = arr[index]
    arr[index] = arr[target]
    arr[target] = temp
    onSaveAdapter({
      ...capacityAdapter,
      [type]: { ...capacityAdapter[type], models: arr },
    })
  }

  function removeAdapterModel(type: 'vision' | 'audioInput', index: number) {
    const arr = capacityAdapter[type].models.filter((_, i) => i !== index)
    onSaveAdapter({
      ...capacityAdapter,
      [type]: { ...capacityAdapter[type], models: arr },
    })
  }
</script>

<div class="flex flex-col gap-3">
  <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
    <div class="min-w-0">
      <p class="text-sm font-medium text-text-main">Capability Adapter</p>
      <p class="text-xs text-text-muted mt-0.5">
        Your model can't read image/audio? Auto-switches to a model in the pool below.
      </p>
    </div>
  </div>
  <div class="flex flex-col gap-4">
    {#each ADAPTER_CONFIGS as cfg (cfg.type)}
      {@const pool = capacityAdapter[cfg.type]}
      {@const isExpanded = expandedByType[cfg.type]}
      {@const visibleModels = isExpanded ? pool.models : pool.models.slice(0, 3)}
      <Card padding="sm" class={`group ${!pool.enabled ? 'opacity-50' : ''}`}>
        <div class="flex min-w-0 flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div class="flex min-w-0 flex-1 items-start gap-3 sm:items-center">
            <Toggle
              checked={pool.enabled}
              onChange={(v) => toggleAdapter(cfg.type, v)}
            />

            <div class="size-8 rounded-lg bg-brand-500/10 flex items-center justify-center shrink-0">
              <span class="material-symbols-outlined text-brand-500 text-[18px]">{cfg.icon}</span>
            </div>

            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-1.5">
                <code class="font-mono text-sm font-medium text-text-main">{cfg.title}</code>
                <span class="text-[10px] text-text-muted">{cfg.subtitle}</span>
              </div>
              <div class="mt-1 flex min-w-0 flex-wrap items-center gap-1">
                {#if pool.models.length === 0}
                  <span class="text-xs text-text-muted italic">No models</span>
                {:else}
                  {#each visibleModels as model, idx}
                    {@const vcaps = cfg.showCaps ? getModelCaps(model) : null}
                    <code
                      class="group/chip inline-flex items-center gap-1 rounded bg-black/5 dark:bg-white/5 px-1.5 py-0.5 font-mono text-xs text-text-muted"
                    >
                      <span>{model}</span>
                      {#if vcaps?.vision}
                        <span class="inline-flex shrink-0" title="Vision — Supports image input">
                          <Eye class="w-3 h-3 text-blue-500 shrink-0" />
                        </span>
                      {/if}
                      {#if vcaps?.reasoning}
                        <span class="inline-flex shrink-0" title="Reasoning — Supports reasoning / thinking">
                          <Brain class="w-3 h-3 text-amber-500 shrink-0" />
                        </span>
                      {/if}
                      <button
                        type="button"
                        onclick={() => moveAdapterModel(cfg.type, idx, -1)}
                        disabled={idx === 0}
                        class="leading-none opacity-0 group-hover/chip:opacity-100 {idx === 0
                          ? 'text-text-muted/20 cursor-not-allowed'
                          : 'text-text-muted hover:text-brand-500'} cursor-pointer"
                        title="Move up"
                      >
                        <ArrowUp class="w-3 h-3" />
                      </button>
                      <button
                        type="button"
                        onclick={() => moveAdapterModel(cfg.type, idx, 1)}
                        disabled={idx === pool.models.length - 1}
                        class="leading-none opacity-0 group-hover/chip:opacity-100 {idx ===
                        pool.models.length - 1
                          ? 'text-text-muted/20 cursor-not-allowed'
                          : 'text-text-muted hover:text-brand-500'} cursor-pointer"
                        title="Move down"
                      >
                        <ArrowDown class="w-3 h-3" />
                      </button>
                      <button
                        type="button"
                        onclick={() => removeAdapterModel(cfg.type, idx)}
                        class="leading-none opacity-0 group-hover/chip:opacity-100 text-text-muted hover:text-red-500 cursor-pointer"
                        title="Remove model"
                      >
                        <X class="w-3 h-3" />
                      </button>
                    </code>
                  {/each}
                  {#if pool.models.length > 3}
                    <button
                      type="button"
                      onclick={() => (expandedByType[cfg.type] = !isExpanded)}
                      class="text-[11px] font-medium text-brand-500 hover:underline cursor-pointer ml-1"
                    >
                      {isExpanded ? 'Show less' : `+${pool.models.length - 3} more`}
                    </button>
                  {/if}
                {/if}
              </div>
            </div>
          </div>

          <div class="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center sm:gap-3 sm:shrink-0">
            <label class="flex items-center gap-1.5 text-xs text-text-muted cursor-pointer select-none">
              <Toggle
                checked={pool.roundRobin}
                disabled={!pool.enabled}
                onChange={(v) => toggleAdapterRoundRobin(cfg.type, v)}
              />
              <span>Round Robin</span>
            </label>
            <Button
              icon="add"
              variant="ghost"
              size="sm"
              onclick={() => onOpenModelPicker(cfg.pickerTarget)}
              disabled={!pool.enabled}
              title={cfg.addTitle}
            >
              Add Model
            </Button>
          </div>
        </div>
      </Card>
    {/each}
  </div>
</div>
