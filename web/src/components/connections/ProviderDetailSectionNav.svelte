<script lang="ts">
  import {
    providerDetailSectionElementId,
    type ProviderDetailSection,
  } from './providerDetailSections'

  interface Props {
    activeSection: ProviderDetailSection
    hasNodeDetails: boolean
    totalConnectionsCount: number
    modelCount: number
    onNavigate: (section: ProviderDetailSection) => void
  }

  let {
    activeSection,
    hasNodeDetails,
    totalConnectionsCount,
    modelCount,
    onNavigate,
  }: Props = $props()

  function navigate(event: MouseEvent, section: ProviderDetailSection) {
    event.preventDefault()
    onNavigate(section)
  }

  function sectionClass(section: ProviderDetailSection): string {
    return `inline-flex items-center gap-1.5 rounded-sm px-3 py-1.5 text-xs font-medium transition-colors cursor-pointer ${
      activeSection === section
        ? 'bg-brand-500/15 text-primary'
        : 'text-text-muted hover:bg-surface-2 hover:text-text-main'
    }`
  }
</script>

<nav
  class="sticky top-0 z-30 flex flex-wrap items-center gap-1 rounded-brand border border-border-subtle bg-bg p-1"
  aria-label="Provider sections"
>
  {#if hasNodeDetails}
    <a
      href="#{providerDetailSectionElementId('details')}"
      onclick={(event) => navigate(event, 'details')}
      aria-current={activeSection === 'details' ? 'location' : undefined}
      class={sectionClass('details')}
    >
      <span class="material-symbols-outlined text-[16px]">tune</span>
      Details
    </a>
  {/if}
  <a
    href="#{providerDetailSectionElementId('connections')}"
    onclick={(event) => navigate(event, 'connections')}
    aria-current={activeSection === 'connections' ? 'location' : undefined}
    class={sectionClass('connections')}
  >
    <span class="material-symbols-outlined text-[16px]">link</span>
    Connections
    <span class="tabular-nums opacity-70">{totalConnectionsCount}</span>
  </a>
  <a
    href="#{providerDetailSectionElementId('models')}"
    onclick={(event) => navigate(event, 'models')}
    aria-current={activeSection === 'models' ? 'location' : undefined}
    class={sectionClass('models')}
  >
    <span class="material-symbols-outlined text-[16px]">smart_toy</span>
    Models
    <span class="tabular-nums opacity-70">{modelCount}</span>
  </a>
  <span class="ml-auto hidden pr-2 text-[11px] text-text-subtle sm:inline">Jump to a section</span>
</nav>
