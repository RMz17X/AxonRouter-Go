<script lang="ts">
  // Port of Next.js ProviderLimits page logic for the Go dashboard quota page.
  // Matches upstream behavior: paginated provider fetch, per-connection quota
  // fetch + localStorage cache, auto-refresh w/ countdown + page visibility,
  // Claude throttling, provider/account filters, codex sort, expiring-first,
  // bulk turn off empty / on available, quota hide/show via settings,
  // and per-connection refresh/toggle/delete actions.
  import { onMount, untrack } from 'svelte'
  import {
    api,
    type CodexResetCredit,
    type ConnectionUsageResponse,
    type GLMResetCard,
    type MiniMaxSignInStatus,
    type ProviderConnection,
  } from '../api/client'
  import {
    getCodexResetCreditExpiryLabel,
    getResetCreditConfirmation,
    getResetCreditWindowTitle,
    newResetCreditIdempotencyKey,
  } from '../lib/codexResetCredit'
  import { PROVIDER_CATALOG } from '../lib/providers'
  import { authTypeLabelFor, normalizeAuthType } from '../lib/authTypes'
  import { copyToClipboard } from '../lib/clipboard'
  import { emailPrivacy, formatEmailLabel } from '../lib/privacy'
  import { notifications } from '../lib/notifications'
  import Toggle from '../lib/ui/Toggle.svelte'
  import Menu from '../lib/ui/Menu.svelte'
  import MenuItem from '../lib/ui/MenuItem.svelte'
  import { maxPanelWidth, placePanel, placementStyle } from '../lib/ui/menuPosition'
  import { portal } from '../lib/ui/portal'
  import { getIconPath } from './connections/types'
  import EditConnectionModal, { type ConnectionUpdate } from './connections/EditConnectionModal.svelte'
  import QuotaTable from './quota/QuotaTable.svelte'
  import AutoPingScheduleModal, {
    type AutoPingSaveResult,
    type AutoPingSchedule,
  } from './quota/AutoPingScheduleModal.svelte'
  import {
    ACCOUNT_FILTER_OPTIONS,
    ACCOUNT_PAGE_SIZE_MAX,
    ACCOUNT_PAGE_SIZE_OPTIONS,
    AUTO_REFRESH_STORAGE_KEY,
    CLAUDE_REFRESH_INTERVAL_MS,
    DEPLETED_QUOTA_THRESHOLD,
    QUOTA_SORT_OPTIONS,
    REFRESH_INTERVAL_MS,
    buildLoadingState,
    calculatePercentage,
    filterQuotaStateByConnections,
    filterQuotasByVisibility,
    getConnectionsEmptyMessage,
    getConnectionsPaginationSummary,
    getHiddenQuotaRows,
    getProviderOptions,
    getQuotaCache,
    getQuotaVisibilityKey,
    getSafePagination,
    getSafeTotals,
    parseQuotaData,
    setQuotaCache,
    shouldResetPage,
    sortVisibleConnections,
    type Pagination,
    type ProviderConnectionLike,
    type QuotaEntry,
    type QuotaVisibility,
    type Totals,
  } from './quota/types'
  import {
    QUOTA_FETCH_CONCURRENCY,
    runQuotaFetchCycle,
    type QuotaFetchTarget,
  } from './quota/fetch'

  const CONNECTIONS_PAGE_SIZE = 20

  /**
   * The shape one provider's auto-ping settings key holds on the server.
   *
   * Two independent halves, exactly as upstream stores them
   * (src/shared/services/quotaAutoPing.js:289-290): `connections` says which
   * accounts opt into the reactive ping, `schedules` says when each account is
   * pinged on its own wall-clock slots. The dashboard only edits the first
   * half today, so the second is carried along verbatim on every write.
   */
  interface AutoPingSettings {
    connections?: Record<string, boolean>
    schedules?: Record<string, unknown>
  }

  interface Props {
    connections?: ProviderConnection[]
  }

  let { connections: initialConns = [] }: Props = $props()

  // ─── State ─────────────────────────────────────────────────────────────────
  let connections = $state<ProviderConnection[]>([])
  // Seeded from the browser's quota cache: a card with a last-known
  // reading renders it immediately and the live pass revalidates in the
  // background, instead of blanking every card to a spinner (or the
  // "No quota limits tracked" empty state) until its read lands — with
  // 176 MiniMax accounts behind a paced fetch gate, that blank window
  // was most of a minute and read as "quota only shows after refresh".
  let quotaData = $state<Record<string, QuotaEntry>>(getQuotaCache())
  let quotaLoading = $state<Record<string, boolean>>({})
  let quotaErrors = $state<Record<string, string>>({})
  let autoRefresh = $state(true)
  let hasHydratedAutoRefresh = $state(false)
  let refreshingAll = $state(false)
  let countdown = $state(60)
  let connectionsLoading = $state(true)
  let deletingId = $state<string | null>(null)
  let togglingId = $state<string | null>(null)
  let bulkToggling = $state(false)

  // Filters
  let providerFilter = $state('all')
  let providerOptions = $state<string[]>([])
  let providerMenuOpen = $state(false)
  // The provider panel is `position: fixed` so it cannot be clipped by the
  // page's scroll container; measuring it against the trigger keeps it on
  // screen at phone widths (issue #224).
  let providerDropdownRoot: HTMLDivElement | null = $state(null)
  let providerDropdownPanel: HTMLDivElement | null = $state(null)
  let providerPanelStyle = $state('')

  /** The panel's preferred width, capped against the viewport at placement. */
  const PROVIDER_PANEL_MIN_WIDTH = '16rem'

  function placeProviderPanel(): void {
    const trigger = providerDropdownRoot?.querySelector('button')
    if (!trigger || !providerDropdownPanel) return
    providerPanelStyle = `${placementStyle(
      placePanel({
        align: 'left',
        rect: trigger.getBoundingClientRect(),
        panelWidth: providerDropdownPanel.offsetWidth,
      }),
    )};max-width:${maxPanelWidth()};min-width:min(${PROVIDER_PANEL_MIN_WIDTH}, ${maxPanelWidth()})`
  }

  let accountFilter = $state('all')
  let searchQuery = $state('')
  let appliedSearch = $state('')
  let quotaSortMode = $state('default')
  let expiringFirst = $state(false)

  // The panel's width is only known once it renders, so placement runs on the
  // render that opens it rather than on the click.
  $effect(() => {
    if (providerMenuOpen && providerDropdownPanel) placeProviderPanel()
  })

  // Pagination
  let page = $state(1)
  let pageSize = $state(CONNECTIONS_PAGE_SIZE)
  let customPageSizeInput = $state(String(CONNECTIONS_PAGE_SIZE))
  let pagination = $state<Pagination>({
    page: 1,
    pageSize: CONNECTIONS_PAGE_SIZE,
    total: 0,
    totalPages: 1,
  })
  let totals = $state<Totals>({ eligibleConnections: 0, providerFilteredConnections: 0 })

  // Quota visibility (hidden rows), persisted via /api/settings quotaVisibility
  let quotaVisibility = $state<QuotaVisibility>({})
  let autoPingMaps = $state<{ claude: Record<string, boolean>; codex: Record<string, boolean> }>({
    claude: {},
    codex: {},
  })
  // The schedule half of the same settings key. It is kept apart from
  // autoPingMaps because the two are independent: the switch says "ping this
  // account when its window resets", the schedule says "ping it at 09:30 /
  // 14:30 / 19:30". Writing one must not delete the other.
  let autoPingSchedules = $state<{
    claude: Record<string, AutoPingSchedule | { enabled: false } | unknown>
    codex: Record<string, AutoPingSchedule | { enabled: false } | unknown>
  }>({
    claude: {},
    codex: {},
  })

  // The connection whose auto-ping settings are being edited. Null closes the
  // modal; the modal seeds its own fields from the same two maps the row reads,
  // so opening it twice in a row cannot show a stale schedule.
  let autoPingEditing = $state<ProviderConnection | null>(null)

  // The operator's own zone for the schedule preview. The browser is the only
  // place that knows it, and it must not be the process default: the dashboard
  // and the scheduler can run in different zones (a container in UTC, a browser
  // in Asia/Ho_Chi_Minh), and a preview labelled with the wrong zone is worse
  // than no preview.
  const localTimezone = $derived(
    (() => {
      try {
        return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
      } catch {
        return 'UTC'
      }
    })()
  )

  // Edit modal state. The modal itself owns its fields and payload (issue #158).
  let editingConnection = $state<ProviderConnection | null>(null)
  let copiedArnId = $state<string | null>(null)

  // Timers
  let intervalTimer: ReturnType<typeof setInterval> | null = null
  let countdownTimer: ReturnType<typeof setInterval> | null = null
  let tickCount = 0
  let initialLoadDone = false

  // ─── Helpers ───────────────────────────────────────────────────────────────

  // The controller of the quota cycle currently in flight, if any. Kept out of
  // $state: it is a cancellation handle, not something the view renders, so
  // putting it in the reactive graph would only add renders nobody reads.
  let quotaCycleController: AbortController | null = null

  function isFatalDisableMessage(msg: string | null | undefined): boolean {
    if (!msg) return false
    const lower = msg.toLowerCase()
    return (
      lower.includes('disabled in this account') ||
      lower.includes('terms of service') ||
      lower.includes('tos_violation') ||
      lower.includes('account disabled') ||
      lower.includes('validation_required') ||
      lower.includes('verify your account') ||
      lower.includes('invalid_grant') ||
      lower.includes('token refresh rejected') ||
      lower.includes('refresh token no longer valid')
    )
  }

  // Display form of a quota message. The backend cleans the messages it
  // returns, but a disabled account's card is populated from the stored
  // lastError, which still holds the raw upstream text (Go URL dumps, raw
  // JSON bodies). Map the known dump shapes to the same short sentences
  // the backend uses; anything else is shown trimmed and length-capped.
  function displayQuotaMessage(raw: string | null | undefined): string {
    const msg = (raw || '').replace(/\s+/g, ' ').trim()
    if (!msg) return ''
    const lower = msg.toLowerCase()
    if (
      lower.includes('terms of service') ||
      lower.includes('tos_violation') ||
      lower.includes('account disabled') ||
      lower.includes('disabled in this account') ||
      lower.includes('account suspended') ||
      lower.includes('validation_required') ||
      lower.includes('verify your account')
    ) {
      return msg.length > 200 ? msg.slice(0, 199) + '…' : msg
    }
    if (
      lower.includes('invalid_grant') ||
      lower.includes('refresh token can no longer be used') ||
      lower.includes('start a new authorization')
    ) {
      return 'Sign-in expired — refresh token no longer valid. Re-authorize this account.'
    }
    if (lower.includes('token refresh rejected')) {
      return 'Sign-in expired — token refresh rejected by the provider. Re-authorize this account.'
    }
    if (lower.includes('context canceled')) {
      return 'Quota check was interrupted before it finished — press Refresh to retry.'
    }
    if (
      lower.includes('context deadline exceeded') ||
      lower.includes('timed out') ||
      lower.includes('timeout')
    ) {
      return 'Quota check timed out — press Refresh to retry.'
    }
    if (
      lower.includes('dial tcp') ||
      lower.includes('connection refused') ||
      lower.includes('no such host') ||
      lower.includes('tls handshake') ||
      lower.includes('proxyconnect') ||
      lower.includes('connection reset')
    ) {
      return 'Could not reach the provider (network or proxy problem) — press Refresh to retry.'
    }
    const brace = msg.indexOf('{')
    if (brace >= 0) {
      const head = msg.slice(0, brace).replace(/[:\-—\s]+$/, '')
      return head.length >= 12 && !head.includes('://')
        ? head + '.'
        : 'The provider returned an error — press Refresh to retry.'
    }
    if (msg.includes('://')) return 'Upstream request failed — press Refresh to retry.'
    return msg.length > 200 ? msg.slice(0, 199) + '…' : msg
  }

  // Runs one full pass over `targets`. Starting a pass supersedes any pass
  // still running: its reads are aborted and its late answers are dropped, so
  // a page change mid-refresh cannot leave rows blank or overwrite the new page.
  async function fetchQuotasFor(
    targets: QuotaFetchTarget[],
    visible: ProviderConnection[],
    force = false,
  ): Promise<void> {
    quotaErrors = filterQuotaStateByConnections(quotaErrors, visible)
    quotaData = filterQuotaStateByConnections(quotaData, visible)

    // Never auto-refresh disabled accounts; populate their message from stored lastError.
    const activeIds = new Set(visible.filter((c) => isActiveConn(c)).map((c) => c.id))
    const activeTargets = targets.filter((t) => activeIds.has(t.id))
    for (const conn of visible) {
      if (!isActiveConn(conn) && !quotaData[conn.id]?.message) {
        const errText =
          typeof conn.lastError === 'string' && conn.lastError.trim()
            ? conn.lastError.trim()
            : 'Account is disabled.'
        quotaData = {
          ...quotaData,
          [conn.id]: {
            quotas: [],
            plan: conn.provider,
            message: displayQuotaMessage(errText),
            raw: null,
          },
        }
      }
    }

    // Rows that already hold a reading keep showing it while this pass
    // revalidates; only rows with nothing to show get the spinner.
    quotaLoading = buildLoadingState(activeTargets.filter((t) => !quotaData[t.id]))

    // Supersede the pass in flight before starting this one. Its reads are
    // aborted, so the browser stops waiting on answers no row will use and the
    // late ones can no longer overwrite the rows below.
    quotaCycleController?.abort()
    const controller = new AbortController()
    quotaCycleController = controller

    // MiniMax daily-claim status rides the same pass: one status read per
    // visible MiniMax row, deduped by the status map (the backend caches
    // the upstream read as well).
    for (const target of activeTargets) {
      const conn = visible.find((c) => c.id === target.id)
      if (conn && isMiniMaxClaimProvider(conn.provider)) void fetchMiniMaxClaimStatus(conn, force)
    }

    await runQuotaFetchCycle<ConnectionUsageResponse>({
      targets: activeTargets,
      signal: controller.signal,
      concurrency: QUOTA_FETCH_CONCURRENCY,
      force,
      fetch: (target, isForced) =>
        api.getConnectionUsage(target.id, isForced, controller.signal),
      onResult: (target, data) => {
        const quotaEntry: QuotaEntry = {
          quotas: parseQuotaData(target.provider, data),
          plan: data?.plan || null,
          message: data?.message ? displayQuotaMessage(data.message) : null,
          raw: data,
        }
        quotaData = { ...quotaData, [target.id]: quotaEntry }
        quotaErrors = { ...quotaErrors, [target.id]: '' }
        quotaLoading = { ...quotaLoading, [target.id]: false }
        setQuotaCache(target.id, quotaEntry)
        if (isFatalDisableMessage(data?.message)) {
          const cur = connections.find((c) => c.id === target.id)
          if (cur && cur.isActive === 1) {
            void api.updateConnection(target.id, { isActive: 0 }).catch(() => {})
          }
          connections = connections.map((c) =>
            c.id === target.id
              ? { ...c, isActive: 0, testStatus: 'disabled', lastError: data?.message || c.lastError }
              : c,
          )
        }
      },
      onError: (target, error) => {
        quotaLoading = { ...quotaLoading, [target.id]: false }
        const message = error instanceof Error ? error.message : String(error)
        // 404-style: the connection was deleted underneath the page, which is
        // not a failure worth showing on a row that is about to disappear.
        if (message.toLowerCase().includes('not found')) return
        quotaErrors = { ...quotaErrors, [target.id]: displayQuotaMessage(message) || 'Failed to fetch quota' }
        if (isFatalDisableMessage(message)) {
          const cur = connections.find((c) => c.id === target.id)
          if (cur && cur.isActive === 1) {
            void api.updateConnection(target.id, { isActive: 0 }).catch(() => {})
          }
          connections = connections.map((c) =>
            c.id === target.id ? { ...c, isActive: 0, testStatus: 'disabled', lastError: message } : c,
          )
        }
      },
      onComplete: () => {
        if (quotaCycleController === controller) quotaCycleController = null
        refreshingAll = false
      },
    })
  }

  const KIRO_METHOD_LABELS: Record<string, string> = {
    'builder-id': 'AWS Builder ID',
    idc: 'IAM Identity Center',
    google: 'Google',
    github: 'GitHub',
    imported: 'Imported Token',
    api_key: 'API Key',
  }

  const AUTO_PING_SETTINGS_KEYS: Record<string, string> = {
    claude: 'claudeAutoPing',
    codex: 'codexAutoPing',
  }

  const AUTO_PING_TOOLTIPS: Record<string, string> = {
    claude: 'When your 5h quota runs out, auto-sends a request the moment it resets so a new window starts right away.',
    codex: 'Auto-starts the next 5h Codex window after reset by sending a tiny request. Consumes a small amount of quota.',
  }

  function kiroMethodLabel(conn: ProviderConnectionLike): string {
    const m = (conn.providerSpecificData as Record<string, unknown> | undefined)?.authMethod as string | undefined
    if (m && KIRO_METHOD_LABELS[m]) return KIRO_METHOD_LABELS[m]
    // The fallback reads the taxonomy instead of inverting one spelling
    // against another: the old `authType === 'api_key' ? 'API Key' : 'OAuth'`
    // called a session account "OAuth" and an API key stored as 'apikey'
    // "OAuth" too.
    return authTypeLabelFor(conn.authType)
  }

  function kiroRegion(conn: ProviderConnectionLike): string {
    const r = (conn.providerSpecificData as Record<string, unknown> | undefined)?.region as string | undefined
    if (r) return r
    const arn = (conn.providerSpecificData as Record<string, unknown> | undefined)?.profileArn
    const seg = typeof arn === 'string' ? arn.split(':')[3] : ''
    return seg || ''
  }

  function getConnectionSecondaryLabel(conn: ProviderConnectionLike): string | null {
    if (conn.name?.trim() && conn.email?.trim() && conn.name.trim() !== conn.email.trim()) {
      return conn.email.trim()
    }
    if (conn.name?.trim() && conn.displayName?.trim() && conn.name.trim() !== conn.displayName.trim()) {
      return conn.displayName.trim()
    }
    return null
  }

  function getCodexResetCreditCount(quota?: QuotaEntry): number {
    const value = (quota?.raw as { resetCredits?: { availableCount?: unknown } } | undefined)?.resetCredits?.availableCount
    const count = typeof value === 'number' ? value : Number(value)
    return Number.isFinite(count) ? Math.max(0, count) : 0
  }

  // Codex reset credits. The counter on the row only says how many are left;
  // opening the chooser is what lists them, so the button costs nothing until
  // it is used.
  let resetCreditConn = $state<ProviderConnection | null>(null)
  let resetCreditList = $state<CodexResetCredit[]>([])
  let resetCreditSelected = $state('')
  let resetCreditLoading = $state(false)
  let resetCreditConsuming = $state(false)
  let resetCreditError = $state('')
  // One key per open session, reused across a retry so a double submit or a
  // retried request cannot redeem the same credit twice.
  let resetCreditIdempotencyKey = $state('')
  // availableCount drives the empty-state wording: a positive count with an
  // empty list means the details could not be read, which is a different
  // situation from having no credits at all.
  let resetCreditCount = $state(0)
  let resetCreditConfirming = $state(false)
  let resetCreditPending = $state<CodexResetCredit | null>(null)

  // GLM Reset Cards (Z.ai international). Mirrors the Codex reset credits flow.
  let glmResetCardConn = $state<ProviderConnection | null>(null)
  let glmResetCardList = $state<GLMResetCard[]>([])
  let glmResetCardSelected = $state('')
  let glmResetCardLoading = $state(false)
  let glmResetCardConsuming = $state(false)
  let glmResetCardError = $state('')
  let glmResetCardCount = $state(0)
  let glmResetCardConfirming = $state(false)
  let glmResetCardPending = $state<GLMResetCard | null>(null)

  // Redeeming spends the credit for good, so the chooser is two-step: pick a
  // credit, then confirm the irreversible action. Ported from OmniRoute's
  // CodexResetCreditsModal.
  function requestResetCredit(credit: CodexResetCredit) {
    if (resetCreditConsuming) return
    resetCreditPending = credit
    resetCreditConfirming = true
    resetCreditError = ''
  }

  function backToResetCreditList() {
    if (resetCreditConsuming) return
    resetCreditConfirming = false
    resetCreditPending = null
    resetCreditError = ''
  }


  function closeResetCredits() {
    if (resetCreditConsuming) return
    resetCreditConn = null
    resetCreditList = []
    resetCreditSelected = ''
    resetCreditError = ''
    resetCreditCount = 0
    resetCreditConfirming = false
    resetCreditPending = null
    resetCreditIdempotencyKey = ''
  }

  async function openResetCredits(conn: ProviderConnection) {
    resetCreditConn = conn
    resetCreditList = []
    resetCreditSelected = ''
    resetCreditError = ''
    resetCreditCount = 0
    resetCreditConfirming = false
    resetCreditPending = null
    // Mint here, not at declare time: an empty key is not "no key", it is a
    // key the server replaces with a fresh one per request, which is exactly
    // the double-redeem this was meant to prevent. Every attempt within one
    // open session then shares a key, so a retried or double-submitted confirm
    // cannot spend a second credit.
    resetCreditIdempotencyKey = newResetCreditIdempotencyKey()
    resetCreditLoading = true
    try {
      const res = await api.listCodexResetCredits(conn.id)
      if (res?.error) {
        resetCreditError = res.error
        resetCreditList = []
        return
      }
      resetCreditList = res?.credits ?? []
      resetCreditCount = res?.availableCount ?? 0
      // The server returns them soonest-expiry first, so the default choice is
      // the one that frees the quota soonest.
      resetCreditSelected = resetCreditList[0]?.selectionToken ?? ''
    } catch (err) {
      resetCreditError = err instanceof Error ? err.message : 'Failed to load reset credits.'
    } finally {
      resetCreditLoading = false
    }
  }

  async function confirmResetCredit() {
    const conn = resetCreditConn
    const credit = resetCreditPending
    // The token is carried from the confirm step, not the radio selection, so
    // exactly the credit the warning was shown for is the one that gets spent.
    // An empty key would let the server mint a fresh one per request, which is
    // the double-spend this guard exists to prevent — refuse rather than send one.
    if (!conn || !credit || resetCreditConsuming || !resetCreditIdempotencyKey) return
    resetCreditConsuming = true
    resetCreditError = ''
    try {
      const res = await api.consumeCodexResetCredit(conn.id, credit.selectionToken, resetCreditIdempotencyKey)
      if (res?.error) {
        resetCreditError = res.error
        return
      }
      resetCreditConn = null
      resetCreditList = []
      resetCreditSelected = ''
      // The quota windows are what the user reset, so re-read them rather than
      // leaving a stale reading on screen.
      await refreshProvider(conn.id, conn.provider)
    } catch (err) {
      resetCreditError = err instanceof Error ? err.message : 'Failed to redeem the reset credit.'
    } finally {
      resetCreditConsuming = false
    }
  }

  // GLM Reset Cards handlers
  function requestGlmResetCard(credit: GLMResetCard) {
    if (glmResetCardConsuming) return
    glmResetCardPending = credit
    glmResetCardConfirming = true
    glmResetCardError = ''
  }

  function backToGlmResetCardList() {
    if (glmResetCardConsuming) return
    glmResetCardConfirming = false
    glmResetCardPending = null
    glmResetCardError = ''
  }

  function closeGlmResetCards() {
    if (glmResetCardConsuming) return
    glmResetCardConn = null
    glmResetCardList = []
    glmResetCardSelected = ''
    glmResetCardError = ''
    glmResetCardCount = 0
    glmResetCardConfirming = false
    glmResetCardPending = null
  }

  async function openGlmResetCards(conn: ProviderConnection) {
    glmResetCardConn = conn
    glmResetCardList = []
    glmResetCardSelected = ''
    glmResetCardError = ''
    glmResetCardCount = 0
    glmResetCardConfirming = false
    glmResetCardPending = null
    glmResetCardLoading = true
    try {
      const res = await api.getGlmResetCards(conn.id)
      if (res?.error) {
        glmResetCardError = res.error
        glmResetCardList = []
        return
      }
      glmResetCardList = res?.cards ?? []
      glmResetCardCount = res?.availableCount ?? 0
      // The server returns them soonest-expiry first, so the default choice is
      // the one that frees the quota soonest.
      glmResetCardSelected = glmResetCardList[0]?.recordId ?? ''
    } catch (err) {
      glmResetCardError = err instanceof Error ? err.message : 'Failed to load GLM reset cards.'
    } finally {
      glmResetCardLoading = false
    }
  }

  async function confirmGlmResetCard() {
    const conn = glmResetCardConn
    const credit = glmResetCardPending
    if (!conn || !credit || glmResetCardConsuming) return
    glmResetCardConsuming = true
    glmResetCardError = ''
    try {
      const res = await api.redeemGlmResetCard(conn.id, { recordId: credit.recordId, type: credit.type })
      if (res?.error) {
        glmResetCardError = res.error
        return
      }
      if (!res?.reset) {
        glmResetCardError = res?.message || 'Failed to redeem the reset card.'
        return
      }
      glmResetCardConn = null
      glmResetCardList = []
      glmResetCardSelected = ''
      // The quota windows are what the user reset, so re-read them rather than
      // leaving a stale reading on screen.
      await refreshProvider(conn.id, conn.provider)
    } catch (err) {
      glmResetCardError = err instanceof Error ? err.message : 'Failed to redeem the GLM reset card.'
    } finally {
      glmResetCardConsuming = false
    }
  }

  // MiniMax Daily Rewards Claim handlers
  let minimaxClaimingId = $state<string | null>(null)
  let minimaxClaimingAll = $state(false)

  // Per-connection daily-claim status, read from the backend status
  // endpoint during the quota pass. A null entry means the read failed;
  // the row then fails open and keeps its Claim button.
  let minimaxClaimStatus = $state<Record<string, MiniMaxSignInStatus | null>>({})
  const minimaxClaimStatusInFlight = new Set<string>()

  function isMiniMaxClaimProvider(provider: string): boolean {
    // Only the two MiniMax Code providers carry a daily check-in streak.
    // `minimax` is an API-key lane with no sign-in and no reward: showing it
    // a Claim button produced a request the backend always refused.
    return provider === 'minimax-code-global' || provider === 'minimax-code'
  }

  async function fetchMiniMaxClaimStatus(conn: ProviderConnection, force = false): Promise<void> {
    if (!force && (conn.id in minimaxClaimStatus || minimaxClaimStatusInFlight.has(conn.id))) return
    minimaxClaimStatusInFlight.add(conn.id)
    try {
      const status = await api.getMiniMaxClaimStatus(conn.id, force)
      minimaxClaimStatus = { ...minimaxClaimStatus, [conn.id]: status ?? null }
    } catch {
      minimaxClaimStatus = { ...minimaxClaimStatus, [conn.id]: null }
    } finally {
      minimaxClaimStatusInFlight.delete(conn.id)
    }
  }

  function markMiniMaxClaimed(conn: ProviderConnection, streakDay: number): void {
    minimaxClaimStatus = {
      ...minimaxClaimStatus,
      [conn.id]: {
        connectionId: conn.id,
        todayStatus: 3,
        dayNo: streakDay,
        points: 0,
        isClaimed: true,
      },
    }
  }

  async function claimMiniMaxSingle(conn: ProviderConnection) {
    if (minimaxClaimingId) return
    minimaxClaimingId = conn.id
    try {
      const res = await api.claimMiniMaxReward(conn.id)
      if (res?.status === 'success') {
        markMiniMaxClaimed(conn, res.streakDay)
        notifications.success(
          `${conn.name || conn.id}: +${res.points} pts (Day ${res.streakDay})`,
          'MiniMax Reward Claimed'
        )
        await refreshProvider(conn.id, conn.provider)
      } else if (res?.status === 'already_claimed') {
        markMiniMaxClaimed(conn, res.streakDay)
        notifications.info(
          `${conn.name || conn.id}: ${res.message || 'Already claimed today'}`,
          'MiniMax Already Claimed'
        )
      } else {
        notifications.error(
          res?.message || res?.error || 'Unknown error',
          'MiniMax Claim Failed'
        )
      }
    } catch (err) {
      notifications.error(
        err instanceof Error ? err.message : 'Failed to claim reward',
        'MiniMax Claim Error'
      )
    } finally {
      minimaxClaimingId = null
    }
  }

  async function claimAllMiniMax() {
    if (minimaxClaimingAll) return
    minimaxClaimingAll = true
    notifications.info(
      'Claiming daily rewards across active MiniMax accounts...',
      'MiniMax Auto-Claim'
    )
    try {
      const res = await api.claimAllMiniMaxRewards()
      if (res?.success) {
        const s = res.summary
        notifications.success(
          `Claimed: ${s.claimed} (+${s.totalPoints} pts) | Already done: ${s.alreadyClaimed} | Errors: ${s.errors} (Total ${s.total})`,
          'MiniMax Auto-Claim Summary'
        )
        minimaxClaimStatus = {}
        await refreshAll(true)
      } else {
        notifications.error(
          res?.error || 'Failed to claim rewards',
          'MiniMax Claim Failed'
        )
      }
    } catch (err) {
      notifications.error(
        err instanceof Error ? err.message : 'Failed to execute bulk claim',
        'MiniMax Claim Error'
      )
    } finally {
      minimaxClaimingAll = false
    }
  }

  async function toggleAutoPing(connId: string, provider: string, enabled: boolean) {
    const key = AUTO_PING_SETTINGS_KEYS[provider]
    if (!key) return

    const currentConnections = autoPingMaps[provider as 'claude' | 'codex'] || {}
    const nextConnections = { ...currentConnections, [connId]: enabled }
    const nextSchedules = autoPingSchedules[provider as 'claude' | 'codex'] || {}

    autoPingMaps = {
      ...autoPingMaps,
      [provider]: nextConnections,
    }

    // Nested shape, Node parity (upstream quotaAutoPing.js:289-290): the
    // connections switch and the schedule map are two independent halves of
    // one settings key. The schedule half is carried along verbatim so
    // flipping a switch never deletes the schedule configured for that
    // account — and the server merges the two halves the same way.
    const payload = {
      [key]: {
        connections: nextConnections,
        schedules: nextSchedules,
      },
    }

    try {
      await api.updateSettings(payload)
    } catch (err) {
      console.error('Failed to update autoPing:', err)
    }
  }

  // Saving the schedule modal writes BOTH halves in one payload: the mode radio
  // decides the reactive switch and the schedule entry together, so a save that
  // only sent `schedules` would leave the switch on and let the reactive ping
  // keep firing alongside the schedule the operator just chose.
  async function saveAutoPingSchedule(result: AutoPingSaveResult) {
    const conn = autoPingEditing
    autoPingEditing = null
    if (!conn) return

    const provider = conn.provider as 'claude' | 'codex'
    const key = AUTO_PING_SETTINGS_KEYS[provider]
    if (!key) return

    const nextConnections = { ...(autoPingMaps[provider] || {}), [conn.id]: result.reactive }
    const nextSchedules = { ...(autoPingSchedules[provider] || {}), [conn.id]: result.schedule }

    autoPingMaps = { ...autoPingMaps, [provider]: nextConnections }
    autoPingSchedules = { ...autoPingSchedules, [provider]: nextSchedules }

    try {
      await api.updateSettings({
        [key]: { connections: nextConnections, schedules: nextSchedules },
      })
    } catch (err) {
      console.error('Failed to update autoPing schedule:', err)
    }
  }

  // Edit modal. Fields, probe and payload live in EditConnectionModal (issue
  // #158); this only decides when it opens and who refreshes the list.
  function openEditModal(conn: ProviderConnection) {
    editingConnection = conn
  }

  async function saveEditingConnection(payload: ConnectionUpdate) {
    if (!editingConnection) return
    await api.updateConnection(editingConnection.id, payload)
    editingConnection = null
    await fetchConnections(page)
  }

  function copyArn(text?: string, id?: string) {
    if (!text || !id) return
    copyToClipboard(text)
    copiedArnId = id
    setTimeout(() => {
      if (copiedArnId === id) copiedArnId = null
    }, 2000)
  }

  function providerLabel(providerId: string): string {
    const cat = PROVIDER_CATALOG.find((p) => p.id === providerId || p.alias === providerId)
    return cat?.name || providerId
  }

  function isConnectionDepleted(conn: ProviderConnection): boolean {
    const quotas = quotaData[conn.id]?.quotas
    if (!quotas?.length) return false
    return quotas.some((q) => {
      if (!q.total || q.total <= 0) return false
      return calculatePercentage(q.used, q.total) <= DEPLETED_QUOTA_THRESHOLD
    })
  }

  function isActiveConn(conn: ProviderConnection): boolean {
    const errStr = typeof conn.lastError === 'string' ? conn.lastError : ''
    if (
      conn.testStatus === 'disabled' ||
      isFatalDisableMessage(errStr) ||
      isFatalDisableMessage(quotaData[conn.id]?.message) ||
      isFatalDisableMessage(quotaErrors[conn.id])
    ) {
      return false
    }
    return conn.isActive === 1
  }

  function getConnectionLabel(conn: ProviderConnectionLike): string | null {
    return conn.name?.trim() || conn.email?.trim() || conn.displayName?.trim() || null
  }
  // ─── Data loading ──────────────────────────────────────────────────────────
  // The MiniMax Code accounts are ranked by their stored credits balance
  // server-side, so the page leads with the accounts that can still pay
  // instead of the first twenty of thousands by priority. The in-page
  // sort stays as the live refinement on top of that order.
  const CREDIT_SORT_PROVIDERS = ['minimax-code', 'minimax-code-global']
  // The remaining sort is a server-side order: the server ranks every
  // account by the binding quota window it has stored, so the order is
  // global instead of per fetched page. It is sent for the Codex filter
  // only, because that is where the operator asks for it. The in-page
  // sort stays as the live refinement on top of the server's order.
  const REMAINING_SORT_MODES = ['remaining-asc', 'remaining-desc']
  async function fetchConnections(targetPage = page): Promise<ProviderConnection[]> {
    try {
      const params = new URLSearchParams({
        page: String(targetPage),
        pageSize: String(pageSize),
        accountStatus: accountFilter,
      })
      // The sort parameter is sent for the MiniMax Code filters only — it is
      // what asks the server for the global richest-first order. Every other
      // filter sends no sort at all, so the server keeps the order it has
      // always produced for them.
      if (CREDIT_SORT_PROVIDERS.includes(providerFilter)) {
        params.set('sort', 'credit-desc')
      } else if (
        providerFilter === 'codex' &&
        REMAINING_SORT_MODES.includes(quotaSortMode)
      ) {
        params.set('sort', quotaSortMode)
      }
      if (providerFilter !== 'all') {
        params.set('provider', providerFilter)
      }
      if (appliedSearch) {
        params.set('search', appliedSearch)
      }
      const data = await api.getProvidersClientPage(params.toString())
      const connectionList = data.connections || []
      connections = connectionList
      providerOptions = getProviderOptions(data.providerOptions)
      pagination = getSafePagination(data.pagination, pageSize)
      totals = getSafeTotals(data.totals, connectionList.length, pagination.total)
      page = data.pagination?.page || targetPage
      return connectionList
    } catch (error) {
      console.error('Error fetching connections:', error)
      connections = []
      providerOptions = []
      pagination = { page: 1, pageSize, total: 0, totalPages: 1 }
      totals = { eligibleConnections: 0, providerFilteredConnections: 0 }
      return []
    }
  }

  // Refreshes one connection on its own. The per-row button must not cancel the
  // page-wide pass still working through the other rows, so this read owns its
  // controller and nothing else aborts it.
  async function fetchQuota(
    connectionId: string,
    provider: string,
    { force = false }: { force?: boolean } = {},
  ): Promise<void> {
    quotaLoading = { ...quotaLoading, [connectionId]: true }
    quotaErrors = { ...quotaErrors, [connectionId]: '' }
    const controller = new AbortController()

    await runQuotaFetchCycle<ConnectionUsageResponse>({
      targets: [{ id: connectionId, provider }],
      signal: controller.signal,
      force,
      fetch: (target, isForced) =>
        api.getConnectionUsage(target.id, isForced, controller.signal),
      onResult: (target, data) => {
        const quotaEntry: QuotaEntry = {
          quotas: parseQuotaData(target.provider, data),
          plan: data?.plan || null,
          message: data?.message ? displayQuotaMessage(data.message) : null,
          raw: data,
        }
        quotaData = { ...quotaData, [target.id]: quotaEntry }
        quotaErrors = { ...quotaErrors, [target.id]: '' }
        quotaLoading = { ...quotaLoading, [target.id]: false }
        setQuotaCache(target.id, quotaEntry)
        if (isFatalDisableMessage(data?.message)) {
          const cur = connections.find((c) => c.id === target.id)
          if (cur && cur.isActive === 1) {
            void api.updateConnection(target.id, { isActive: 0 }).catch(() => {})
          }
          connections = connections.map((c) =>
            c.id === target.id
              ? { ...c, isActive: 0, testStatus: 'disabled', lastError: data?.message || c.lastError }
              : c,
          )
        }
      },
      onError: (target, error) => {
        quotaLoading = { ...quotaLoading, [target.id]: false }
        const message = error instanceof Error ? error.message : String(error)
        // 404-style: the connection is gone, which is not a failure worth
        // showing on a row that is about to disappear.
        if (message.toLowerCase().includes('not found')) return
        quotaErrors = { ...quotaErrors, [target.id]: displayQuotaMessage(message) || 'Failed to fetch quota' }
        if (isFatalDisableMessage(message)) {
          const cur = connections.find((c) => c.id === target.id)
          if (cur && cur.isActive === 1) {
            void api.updateConnection(target.id, { isActive: 0 }).catch(() => {})
          }
          connections = connections.map((c) =>
            c.id === target.id ? { ...c, isActive: 0, testStatus: 'disabled', lastError: message } : c,
          )
        }
      },
    })
  }

  async function refreshProvider(connectionId: string, provider: string): Promise<void> {
    if (isMiniMaxClaimProvider(provider)) {
      const conn = connections.find((c) => c.id === connectionId)
      if (conn) void fetchMiniMaxClaimStatus(conn, true)
    }
    await fetchQuota(connectionId, provider, { force: true })
  }

  async function refreshAll(force = false): Promise<void> {
    if (refreshingAll) return
    refreshingAll = true
    countdown = REFRESH_INTERVAL_MS / 1000

    if (force) {
      minimaxClaimStatus = {}
    }

    // Throttle Claude: poll its quota every Nth auto-tick (manual force bypasses)
    const tick = ++tickCount
    const claudeEvery = Math.round(CLAUDE_REFRESH_INTERVAL_MS / REFRESH_INTERVAL_MS)
    const shouldFetch = (conn: ProviderConnection) =>
      force || conn.provider !== 'claude' || tick % claudeEvery === 0

    try {
      const visibleConnections = await fetchConnections(page)
      await fetchQuotasFor(visibleConnections.filter(shouldFetch), visibleConnections, force)
    } catch (error) {
      console.error('Error refreshing all providers:', error)
      refreshingAll = false
    }
  }

  // ─── Connection actions ────────────────────────────────────────────────────
  async function handleDeleteConnection(id: string): Promise<void> {
    if (!window.confirm('Delete this connection?')) return
    deletingId = id
    try {
      await api.deleteConnection(id)
      const cache = getQuotaCache()
      if (cache[id]) {
        delete cache[id]
        try {
          window.localStorage.setItem('quotaCacheData', JSON.stringify(cache))
        } catch (e) {
          console.error('Error deleting cache entry:', e)
        }
      }
      // Reconcile page after delete (stay on page or move back if empty)
      await fetchConnections(page)
    } catch (error) {
      console.error('Error deleting connection:', error)
    } finally {
      deletingId = null
    }
  }

  async function handleToggleConnectionActive(id: string, nextActive: boolean): Promise<void> {
    togglingId = id
    try {
      await api.updateConnection(id, { isActive: nextActive ? 1 : 0 })
      connections = connections.map((c) =>
        c.id === id ? { ...c, isActive: nextActive ? 1 : 0 } : c,
      )
    } catch (error) {
      console.error('Error updating connection status:', error)
    } finally {
      togglingId = null
    }
  }

  async function bulkSetActive(targetIds: string[], nextActive: boolean): Promise<void> {
    if (!targetIds.length || bulkToggling) return
    bulkToggling = true
    try {
      await Promise.allSettled(
        targetIds.map((id) =>
          api.updateConnection(id, { isActive: nextActive ? 1 : 0 }).then(() => {
            connections = connections.map((c) =>
              c.id === id ? { ...c, isActive: nextActive ? 1 : 0 } : c,
            )
          }),
        ),
      )
    } catch (error) {
      console.error('Error bulk toggling connections:', error)
    } finally {
      bulkToggling = false
    }
  }

  function handleDisableDepleted(): void {
    const ids = connections
      .filter((c) => isActiveConn(c) && isConnectionDepleted(c))
      .map((c) => c.id)
    void bulkSetActive(ids, false)
  }

  function handleEnableAvailable(): void {
    const ids = connections
      .filter((c) => !isActiveConn(c) && !isConnectionDepleted(c))
      .map((c) => c.id)
    void bulkSetActive(ids, true)
  }

  function handleSearch(): void {
    appliedSearch = searchQuery.trim()
    page = 1
    void fetchConnections(1)
  }

  function handleClearSearch(): void {
    searchQuery = ''
    if (appliedSearch) {
      appliedSearch = ''
      page = 1
      void fetchConnections(1)
    }
  }

  // Cooldown reset (operator request): clears rate-limit parks, OAuth
  // parks and model locks through the bulk reset's cooldown action.
  // Disabled accounts are never touched — a ToS disable is a separate
  // state with its own appeal path, not a cooldown.
  let resettingCooldowns = $state(false)

  async function resetCooldownFor(conn: ProviderConnection): Promise<void> {
    try {
      await api.bulkResetStatus({ ids: [conn.id], action: 'cooldown' })
      await fetchQuota(conn.id, conn.provider, { force: true })
    } catch (error) {
      console.error('Error resetting cooldown:', error)
    }
  }

  // Verification check (operator request): test-call the chat API for
  // one validation-flagged account from its tracker row. If the gate is
  // gone, the backend enables the account in the same call and the
  // forced quota re-read shows the live quota table; if it is still
  // gated, the response's freshly minted verification URL is kept here
  // (never stored server-side, fragment 1061) and the row swaps its
  // "Verifikasi Akun" button for that link. The usage read runs the
  // same release check on its own for flagged accounts, so this button
  // is the explicit, immediate form of that system check.
  let checkingVerificationId = $state<string | null>(null)
  let freshVerifyUrlByConn = $state<Record<string, string>>({})

  const VALIDATION_ERROR_MARKERS = ['validation_required', 'verify your account']

  function isValidationFlagged(conn: ProviderConnection): boolean {
    if (typeof conn.status === 'string' && conn.status.toLowerCase() === 'validation_required')
      return true
    // This view's list payload (/api/providers/client) folds a parked
    // validation row into effectiveStatus 'disabled' — the canonical
    // status engine has no validation verdict — so the flag alone
    // never matches here and the stored error's markers are the tell,
    // the same fallback connectionHealth uses on the provider page.
    const lastError = typeof conn.lastError === 'string' ? conn.lastError.toLowerCase() : ''
    return (
      conn.effectiveStatus === 'disabled' &&
      VALIDATION_ERROR_MARKERS.some((marker) => lastError.includes(marker))
    )
  }

  async function checkVerification(conn: ProviderConnection): Promise<void> {
    if (checkingVerificationId) return
    checkingVerificationId = conn.id
    try {
      const res = await api.testConnection(conn.id)
      if (res?.verificationUrl) {
        freshVerifyUrlByConn = { ...freshVerifyUrlByConn, [conn.id]: res.verificationUrl }
      } else if (res?.valid) {
        const next = { ...freshVerifyUrlByConn }
        delete next[conn.id]
        freshVerifyUrlByConn = next
      }
    } catch {
      // The refreshed row state carries the outcome.
    } finally {
      checkingVerificationId = null
      await fetchQuota(conn.id, conn.provider, { force: true })
    }
  }

  // The tracker refreshes its list on its own cycle (auto-refresh,
  // quota re-reads, mutations). When a refresh shows an account is no
  // longer flagged — e.g. the usage auto-check released it server-side
  // — the fresh URL kept from an earlier test is stale, so the row
  // drops it on the refresh itself instead of waiting for another
  // Verifikasi press. Connections absent from the fresh list are left
  // alone: absence is not a verdict.
  $effect(() => {
    const byId = new Map(connections.map((c) => [c.id, c]))
    untrack(() => {
      const stale = Object.keys(freshVerifyUrlByConn).filter((id) => {
        const conn = byId.get(id)
        return conn !== undefined && !isValidationFlagged(conn)
      })
      if (stale.length === 0) return
      const next = { ...freshVerifyUrlByConn }
      for (const id of stale) delete next[id]
      freshVerifyUrlByConn = next
    })
  })

  async function handleResetAllCooldowns(): Promise<void> {
    if (resettingCooldowns) return
    if (
      !window.confirm(
        'Reset cooldowns and model locks for all active connections? Disabled accounts are not touched.',
      )
    )
      return
    resettingCooldowns = true
    try {
      if (providerFilter !== 'all') {
        await api.bulkResetStatus({ provider: providerFilter, action: 'cooldown' })
      } else {
        for (const provider of providerOptions) {
          await api.bulkResetStatus({ provider, action: 'cooldown' })
        }
      }
      await fetchConnections(page)
      await refreshAll(true)
    } catch (error) {
      console.error('Error resetting all cooldowns:', error)
    } finally {
      resettingCooldowns = false
    }
  }

  // ─── Quota visibility ──────────────────────────────────────────────────────
  async function updateQuotaVisibility(
    nextVisibility: QuotaVisibility,
    previousVisibility: QuotaVisibility,
  ): Promise<void> {
    quotaVisibility = nextVisibility
    try {
      await api.patchSettings({ quotaVisibility: nextVisibility })
    } catch (error) {
      console.error('Error updating quota visibility:', error)
      quotaVisibility = previousVisibility
    }
  }

  function antigravityFamilyUnhide(hidden: Set<string>, key: string): void {
    // Hiding an antigravity family row unhides its member rows
    if (key === 'gemini') {
      for (const k of hidden) {
        if (k.startsWith('gemini-') && !k.includes('image')) hidden.delete(k)
      }
    } else if (key === 'claude') {
      for (const k of hidden) {
        if (k.startsWith('claude-')) hidden.delete(k)
      }
    }
  }

  function handleHideQuota(provider: string, quotaRow: { modelKey?: string; name?: string }): void {
    const key = getQuotaVisibilityKey(quotaRow)
    if (!provider || !key) return
    const previous = quotaVisibility
    const providerVisibility = previous[provider] || {}
    const hidden = new Set(providerVisibility.hidden || [])
    hidden.add(key)
    antigravityFamilyUnhide(hidden, key)
    const next: QuotaVisibility = {
      ...previous,
      [provider]: { ...providerVisibility, hidden: [...hidden] },
    }
    void updateQuotaVisibility(next, previous)
  }

  function handleShowQuota(provider: string, quotaRow: { modelKey?: string; name?: string }): void {
    const key = getQuotaVisibilityKey(quotaRow)
    if (!provider || !key) return
    const previous = quotaVisibility
    const providerVisibility = previous[provider] || {}
    const hidden = new Set(providerVisibility.hidden || [])
    hidden.delete(key)
    antigravityFamilyUnhide(hidden, key)
    const next: QuotaVisibility = {
      ...previous,
      [provider]: { ...providerVisibility, hidden: [...hidden] },
    }
    void updateQuotaVisibility(next, previous)
  }

  // ─── Derived ───────────────────────────────────────────────────────────────
  let sortedConnections = $derived.by<ProviderConnection[]>(() =>
    sortVisibleConnections(
      connections as ProviderConnectionLike[],
      quotaData,
      expiringFirst,
      providerFilter,
      quotaSortMode,
    ) as ProviderConnection[],
  )

  let hasEligibleConnections = $derived(totals.eligibleConnections > 0)
  let hasVisibleConnections = $derived(sortedConnections.length > 0)
  let emptyState = $derived(getConnectionsEmptyMessage(totals, providerFilter, accountFilter))
  let connectionsPageSummary = $derived(getConnectionsPaginationSummary(pagination))
  let isCustomPageSize = $derived(!ACCOUNT_PAGE_SIZE_OPTIONS.includes(pageSize))
  let selectedProviderLabel = $derived(
    providerFilter === 'all' ? 'All providers' : providerLabel(providerFilter),
  )

  // ─── Auto-refresh lifecycle ────────────────────────────────────────────────
  function stopTimers(): void {
    if (intervalTimer) {
      clearInterval(intervalTimer)
      intervalTimer = null
    }
    if (countdownTimer) {
      clearInterval(countdownTimer)
      countdownTimer = null
    }
  }

  function startTimers(): void {
    stopTimers()
    intervalTimer = setInterval(() => {
      void refreshAll()
    }, REFRESH_INTERVAL_MS)
    countdownTimer = setInterval(() => {
      countdown = countdown <= 1 ? REFRESH_INTERVAL_MS / 1000 : countdown - 1
    }, 1000)
  }

  // Persist auto-refresh preference
  $effect(() => {
    if (!hasHydratedAutoRefresh) return
    window.localStorage.setItem(AUTO_REFRESH_STORAGE_KEY, String(autoRefresh))
  })

  // Start/stop timers on auto-refresh changes
  $effect(() => {
    if (!hasHydratedAutoRefresh) return
    if (autoRefresh) {
      startTimers()
    } else {
      stopTimers()
    }
    return () => stopTimers()
  })

  // Refetch connections & auto-fetch quotas when pagination/filter inputs change
  // (skip first run; the initial load happens in onMount)
  $effect(() => {
    void page
    void pageSize
    void accountFilter
    void providerFilter
    if (!initialLoadDone) return
    void (async () => {
      connectionsLoading = true
      const visible = await fetchConnections(page)
      connectionsLoading = false
      await fetchQuotasFor(visible, visible)
    })()
  })

  onMount(() => {
    // Seed from props to avoid a flash of empty state
    if (initialConns.length > 0 && connections.length === 0) {
      connections = initialConns
    }

  // A filter is not navigation, so the URL is rewritten rather than pushed:
  // the back button must not walk through every provider the operator clicked
  // through. 'all' removes the parameter instead of pinning it.
  $effect(() => {
    void providerFilter
    if (!initialLoadDone || typeof window === 'undefined') return
    const url = new URL(window.location.href)
    if (providerFilter && providerFilter !== 'all') {
      url.searchParams.set('provider', providerFilter)
    } else {
      url.searchParams.delete('provider')
    }
    if (url.href !== window.location.href) {
      window.history.replaceState(window.history.state, '', url)
    }
  })

  // The accounts page rides in the URL on the same terms, so a refresh
  // lands on the page the operator left instead of restarting at page 1.
  // Page 1 removes the parameter instead of pinning it.
  $effect(() => {
    void page
    if (!initialLoadDone || typeof window === 'undefined') return
    const url = new URL(window.location.href)
    if (page > 1) {
      url.searchParams.set('page', String(page))
    } else {
      url.searchParams.delete('page')
    }
    if (url.href !== window.location.href) {
      window.history.replaceState(window.history.state, '', url)
    }
  })

  // An unknown provider yields an empty list and an empty dropdown, so the
  // deep link is released once the real option list is known.
  $effect(() => {
    if (!initialLoadDone || providerFilter === 'all') return
    if (providerOptions.length === 0) return
    if (providerOptions.includes(providerFilter)) return
    providerFilter = 'all'
  })

    // A ?provider= deep link must survive a reload and be shareable, so the
    // filter starts from the URL rather than always 'all'. An unknown value is
    // kept until the option list arrives, then dropped — ignoring it up front
    // would silently un-filter the page for anyone holding an old bookmark.
    const deepLinkProvider = new URLSearchParams(window.location.search).get('provider')
    if (deepLinkProvider) providerFilter = deepLinkProvider

    // A ?page= deep link survives a reload the same way: the accounts
    // pagination starts from the URL rather than always page 1. An
    // out-of-range page is clamped by the server on the first fetch,
    // and the write-back below then corrects the URL to match.
    const deepLinkPage = Number.parseInt(
      new URLSearchParams(window.location.search).get('page') ?? '',
      10,
    )
    if (Number.isFinite(deepLinkPage) && deepLinkPage > 1) page = deepLinkPage

    // Hydrate auto-refresh preference
    const stored = window.localStorage.getItem(AUTO_REFRESH_STORAGE_KEY)
    autoRefresh = stored === null ? true : stored === 'true'
    hasHydratedAutoRefresh = true

    // Hydrate quota data from localStorage cache if available
    try {
      const cached = getQuotaCache()
      if (cached && Object.keys(cached).length > 0) {
        quotaData = { ...cached }
      }
    } catch {}

    // Load quota visibility settings
    api
      .getSettings()
      .then((s) => {
        const raw = s as unknown as Record<string, unknown>
        quotaVisibility = (raw?.quotaVisibility as QuotaVisibility) || {}
        // Nested shape from the server (Node parity): the settings key holds
        // two independent halves — the connections switch and the schedule map.
        const claudeConfig = raw?.claudeAutoPing as AutoPingSettings | undefined
        const codexConfig = raw?.codexAutoPing as AutoPingSettings | undefined

        autoPingMaps = {
          claude: claudeConfig?.connections || {},
          codex: codexConfig?.connections || {},
        }
        autoPingSchedules = {
          claude: claudeConfig?.schedules || {},
          codex: codexConfig?.schedules || {},
        }
      })
      .catch(() => {})

    // Initial data load
    void (async () => {
      connectionsLoading = true
      const visibleConnections = await fetchConnections(page)
      connectionsLoading = false
      initialLoadDone = true
      await fetchQuotasFor(visibleConnections, visibleConnections)
    })()

    // Pause auto-refresh when tab hidden (Page Visibility API)
    function handleVisibilityChange(): void {
      if (document.hidden) {
        stopTimers()
      } else if (autoRefresh && hasHydratedAutoRefresh) {
        startTimers()
      }
    }
    document.addEventListener('visibilitychange', handleVisibilityChange)

    // The provider filter closes when a click lands outside either the trigger
    // or the panel. The panel is `position: fixed` and detached from the
    // trigger's subtree, so `closest()` on an ancestor id would no longer
    // cover it (issue #224).
    function handleDocClick(e: MouseEvent): void {
      const target = e.target as HTMLElement | null
      if (
        !providerDropdownRoot?.contains(target) &&
        !providerDropdownPanel?.contains(target)
      ) {
        providerMenuOpen = false
      }
    }
    document.addEventListener('click', handleDocClick)

    function repositionProviderPanel(): void {
      placeProviderPanel()
    }
    window.addEventListener('resize', repositionProviderPanel)
    window.addEventListener('scroll', repositionProviderPanel, true)

    return () => {
      stopTimers()
      document.removeEventListener('visibilitychange', handleVisibilityChange)
      document.removeEventListener('click', handleDocClick)
      window.removeEventListener('resize', repositionProviderPanel)
      window.removeEventListener('scroll', repositionProviderPanel, true)
    }
  })

  // ─── Page-size handlers ────────────────────────────────────────────────────
  function handlePageSizeChange(nextPageSize: number): void {
    page = 1
    pageSize = nextPageSize
    customPageSizeInput = String(nextPageSize)
  }

  function commitCustomPageSize(): void {
    const parsed = Number.parseInt(customPageSizeInput, 10)
    if (!Number.isFinite(parsed)) {
      customPageSizeInput = String(pageSize)
      return
    }
    const next = Math.min(ACCOUNT_PAGE_SIZE_MAX, Math.max(1, parsed))
    page = 1
    pageSize = next
    customPageSizeInput = String(next)
  }

  function handleCustomPageSizeKeydown(event: KeyboardEvent): void {
    if (event.key !== 'Enter') return
    commitCustomPageSize()
  }

  function handleAccountFilterChange(): void {
    page = 1
  }

  // The remaining order is decided by the server, so changing the sort
  // mode has to ask for the connections again — the page that is already
  // loaded is only the fetched slice of the global order. The in-page
  // sort still refines what comes back.
  //
  // Changing the page already refetches through the pagination effect, so
  // this only fetches when the page did not move.
  function handleQuotaSortChange(): void {
    if (page === 1) {
      void fetchConnections(1)
      return
    }
    page = 1
  }

  function selectProviderFilter(next: string): void {
    if (shouldResetPage(providerFilter, next)) page = 1
    providerFilter = next
    providerMenuOpen = false
  }
</script>

<div class="space-y-6">
  <!-- Header Controls -->
  <!-- Header Controls: what the operator filters by stays visible, and every
       verb moves into one menu. Email masking, expiring-first ordering, both
       bulk toggles, auto-refresh and refresh were six more controls in this
       row, which is what made it wrap onto a second line (issue #224). -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-end">
    <div class="flex flex-wrap items-center gap-1.5">
      <!-- Provider filter dropdown -->
      <div class="relative" bind:this={providerDropdownRoot}>
        <button
          type="button"
          onclick={() => (providerMenuOpen = !providerMenuOpen)}
          class="flex h-8 items-center justify-between gap-1 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main transition-colors hover:bg-surface-3"
          aria-haspopup="menu"
          aria-expanded={providerMenuOpen}
          title="Filter quota providers"
        >
          <span class="flex min-w-0 items-center gap-1.5">
            {#if providerFilter === 'all'}
              <span class="material-symbols-outlined text-[14px] text-text-muted">apps</span>
            {:else}
              <img
                src={getIconPath(providerFilter)}
                alt={providerFilter}
                class="size-[18px] rounded object-contain"
                onerror={(e) => {
                  ;(e.currentTarget as HTMLImageElement).style.display = 'none'
                }}
              />
            {/if}
            <span class="hidden truncate lg:inline">{selectedProviderLabel}</span>
          </span>
          <span class="material-symbols-outlined text-[14px] text-text-muted">expand_more</span>
        </button>

        {#if providerMenuOpen}
          <div
            use:portal
            bind:this={providerDropdownPanel}
            role="menu"
            aria-label="Filter quota providers"
            tabindex="-1"
            style={providerPanelStyle}
            class="fixed z-50 w-max rounded-xl border border-border bg-surface p-1.5 shadow-[var(--shadow-elev)]"
          >
            <button
              type="button"
              onclick={() => selectProviderFilter('all')}
              class="flex w-full items-center gap-3 rounded-xl px-3 py-2.5 text-left text-sm transition-colors {providerFilter ===
              'all'
                ? 'bg-brand-500/10 text-brand-500'
                : 'text-text-main hover:bg-surface-2'}"
            >
              <span class="material-symbols-outlined text-[22px]">apps</span>
              <span class="font-medium">All providers</span>
              {#if providerFilter === 'all'}
                <span class="material-symbols-outlined ml-auto text-[20px]">check</span>
              {/if}
            </button>
            <div class="my-1 h-px bg-border-subtle"></div>
            <div class="max-h-72 overflow-y-auto pr-1">
              {#each providerOptions as prov (prov)}
                <button
                  type="button"
                  onclick={() => selectProviderFilter(prov)}
                  class="flex w-full items-center gap-3 rounded-xl px-3 py-2.5 text-left text-sm transition-colors {providerFilter ===
                  prov
                    ? 'bg-brand-500/10 text-brand-500'
                    : 'text-text-main hover:bg-surface-2'}"
                >
                  <img
                    src={getIconPath(prov)}
                    alt={prov}
                    class="size-6 rounded-md object-contain"
                    onerror={(e) => {
                      ;(e.currentTarget as HTMLImageElement).style.display = 'none'
                    }}
                  />
                  <span class="font-medium">{providerLabel(prov)}</span>
                  {#if providerFilter === prov}
                    <span class="material-symbols-outlined ml-auto text-[20px]">check</span>
                  {/if}
                </button>
              {/each}
            </div>
          </div>
        {/if}
      </div>

      <!-- Search -->
      <form
        onsubmit={(e) => {
          e.preventDefault()
          handleSearch()
        }}
        class="flex items-center gap-1"
      >
        <input
          bind:value={searchQuery}
          type="search"
          placeholder="Search name or email"
          aria-label="Search connections by name or email"
          class="h-8 w-44 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors placeholder:text-text-muted"
        />
        <button
          type="submit"
          aria-label="Search"
          title="Search"
          class="flex h-8 w-8 cursor-pointer items-center justify-center rounded-lg border border-border-subtle bg-surface-2 text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main"
        >
          <span class="material-symbols-outlined text-[18px]">search</span>
        </button>
        {#if appliedSearch}
          <button
            type="button"
            onclick={handleClearSearch}
            aria-label="Clear search"
            title="Clear search"
            class="flex h-8 w-8 cursor-pointer items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main"
          >
            <span class="material-symbols-outlined text-[18px]">close</span>
          </button>
        {/if}
      </form>

      <!-- Account status filter -->
      <select
        bind:value={accountFilter}
        onchange={handleAccountFilterChange}
        class="h-8 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
        aria-label="Filter accounts by status"
      >
        {#each ACCOUNT_FILTER_OPTIONS as option (option.value)}
          <option value={option.value}>{option.label}</option>
        {/each}
      </select>

      <!-- Codex quota sort -->
      {#if providerFilter === 'codex'}
        <select
          bind:value={quotaSortMode}
          onchange={handleQuotaSortChange}
          class="h-8 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
          aria-label="Sort Codex quotas by remaining"
        >
          {#each QUOTA_SORT_OPTIONS as option (option.value)}
            <option value={option.value}>{option.label}</option>
          {/each}
        </select>
      {/if}

      <!-- Dedicated Force Refresh Button -->
      <button
        type="button"
        onclick={() => refreshAll(true)}
        disabled={refreshingAll || connectionsLoading}
        aria-label="Refresh all quotas now"
        title="Refresh all quotas now (Force live update)"
        class="flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-border-subtle bg-surface-2 px-2.5 text-xs text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-50"
      >
        <span class="material-symbols-outlined text-[16px] {refreshingAll ? 'animate-spin' : ''}">refresh</span>
        <span class="hidden sm:inline">Refresh</span>
      </button>

      <Menu label="Quota tracker actions" triggerIcon="tune" minWidth="17rem">
        <MenuItem
          label={$emailPrivacy ? 'Show full emails' : 'Mask emails'}
          icon={$emailPrivacy ? 'visibility' : 'visibility_off'}
          onSelect={() => emailPrivacy.toggle()}
        />
        <MenuItem
          label="Expiring first"
          icon="hourglass_top"
          checkbox
          pressed={expiringFirst}
          onSelect={() => (expiringFirst = !expiringFirst)}
        />

        <div class="my-1 border-t border-border-subtle" role="separator"></div>

        <MenuItem
          label="Disable depleted accounts"
          icon="block"
          disabled={bulkToggling}
          onSelect={handleDisableDepleted}
        />
        <MenuItem
          label="Enable accounts with quota"
          icon="check_circle"
          disabled={bulkToggling}
          onSelect={handleEnableAvailable}
        />

        <div class="my-1 border-t border-border-subtle" role="separator"></div>

        <MenuItem
          label="Reset all cooldowns"
          icon="lock_reset"
          disabled={resettingCooldowns}
          onSelect={handleResetAllCooldowns}
        />

        <div class="my-1 border-t border-border-subtle" role="separator"></div>

        <MenuItem
          label="Auto-refresh"
          icon="sync"
          checkbox
          pressed={autoRefresh}
          note={autoRefresh ? `${countdown}s` : ''}
          onSelect={() => (autoRefresh = !autoRefresh)}
        />
        <MenuItem
          label="Refresh all"
          icon="refresh"
          disabled={refreshingAll}
          onSelect={() => refreshAll(true)}
        />
        <MenuItem
          label={minimaxClaimingAll ? "Claiming MiniMax..." : "Claim all MiniMax"}
          icon="card_giftcard"
          disabled={minimaxClaimingAll}
          onSelect={() => claimAllMiniMax()}
        />
      </Menu>
    </div>
  </div>

  <!-- Expiring-first notice -->
  {#if expiringFirst}
    <div
      class="rounded-xl border border-amber-500/20 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300"
    >
      Expiring-first currently reorders accounts inside the current page. Cross-page ordering still
      follows backend pagination.
    </div>
  {/if}

  <!-- Empty states -->
  {#if !connectionsLoading && !hasEligibleConnections}
    <div
      class="rounded-xl border border-border-subtle bg-surface p-12 text-center shadow-[var(--shadow-soft)]"
    >
      <span class="material-symbols-outlined text-[64px] text-text-muted opacity-20">
        {emptyState.icon}
      </span>
      <h3 class="mt-4 text-lg font-semibold text-text-main">{emptyState.title}</h3>
      <p class="mx-auto mt-2 max-w-md text-sm text-text-muted">{emptyState.description}</p>
    </div>
  {:else if !connectionsLoading && !hasVisibleConnections}
    <div
      class="rounded-xl border border-border-subtle bg-surface p-12 text-center shadow-[var(--shadow-soft)]"
    >
      <span class="material-symbols-outlined text-[64px] text-text-muted opacity-20">
        {emptyState.icon}
      </span>
      <h3 class="mt-4 text-lg font-semibold text-text-main">{emptyState.title}</h3>
      <p class="mx-auto mt-2 max-w-md text-sm text-text-muted">{emptyState.description}</p>
    </div>
  {:else}
    <!-- Provider cards: 2 columns, compact -->
    <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
      {#each sortedConnections as conn (conn.id)}
        {@const isActive = isActiveConn(conn)}
        {@const quota = quotaData[conn.id]}
        {@const isLoading = quotaLoading[conn.id]}
        {@const error = quotaErrors[conn.id]}
        {@const rowBusy = deletingId === conn.id || togglingId === conn.id}
        {@const rawQuotas = quota?.quotas || []}
        {@const visibleQuotas = filterQuotasByVisibility(conn.provider, rawQuotas, quotaVisibility)}
        {@const hiddenQuotaRows = getHiddenQuotaRows(conn.provider, rawQuotas, quotaVisibility)}

        <div
          class="flex min-w-0 flex-col overflow-hidden rounded-brand-lg border border-border-subtle bg-surface shadow-[var(--shadow-soft)] {isActive
            ? ''
            : 'opacity-60'}"
        >
          <!-- Card header -->
          <div class="border-b border-border-subtle px-3 py-2">
            <div class="flex items-center justify-between gap-2">
              <div class="flex min-w-0 items-center gap-2">
                <div
                  class="flex h-8 w-8 shrink-0 items-center justify-center overflow-hidden rounded-md"
                >
                  <img
                    src={getIconPath(conn.provider)}
                    alt={conn.provider}
                    class="size-8 object-contain"
                    onerror={(e) => {
                      ;(e.currentTarget as HTMLImageElement).style.display = 'none'
                    }}
                  />
                </div>
                <div class="min-w-0">
                  <h3 class="truncate text-sm font-semibold text-text-main">
                    {providerLabel(conn.provider)}
                  </h3>
                  {#if getConnectionLabel(conn)}
                    <p class="truncate text-xs text-text-muted">{formatEmailLabel(getConnectionLabel(conn), $emailPrivacy)}</p>
                  {/if}
                  {#if getConnectionSecondaryLabel(conn)}
                    <p class="truncate text-[11px] text-text-muted/80">{formatEmailLabel(getConnectionSecondaryLabel(conn), $emailPrivacy)}</p>
                  {/if}
                  {#if conn.provider === 'kiro'}
                    <div class="mt-1 flex flex-wrap items-center gap-1">
                      <span class="rounded-full bg-brand-500/10 px-2 py-0.5 text-[10px] font-semibold text-brand-600 dark:text-brand-300">
                        {kiroMethodLabel(conn)}
                      </span>
                      {#if kiroRegion(conn)}
                        <span class="rounded-full bg-blue-500/10 px-2 py-0.5 text-[10px] font-semibold text-blue-600 dark:text-blue-400">
                          {kiroRegion(conn)}
                        </span>
                      {/if}
                      <span
                        class="rounded-full px-2 py-0.5 text-[10px] font-semibold {!isActive
                          ? 'bg-surface-3 text-text-muted'
                          : conn.testStatus === 'active' || conn.testStatus === 'success'
                            ? 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'
                            : conn.testStatus === 'error' ||
                                conn.testStatus === 'expired' ||
                                conn.testStatus === 'unavailable'
                              ? 'bg-red-500/10 text-red-600 dark:text-red-400'
                              : 'bg-surface-3 text-text-muted'}"
                      >
                        {!isActive ? 'disabled' : conn.testStatus || 'unknown'}
                      </span>
                      {#if (conn.providerSpecificData as Record<string, unknown> | undefined)?.profileArn}
                        {@const profileArn = String((conn.providerSpecificData as Record<string, unknown>).profileArn)}
                        <button
                          type="button"
                          onclick={() => copyArn(profileArn, conn.id)}
                          title={profileArn}
                          class="inline-flex max-w-full items-center gap-1 rounded-full border border-border-subtle px-2 py-0.5 text-[10px] text-text-muted transition-colors hover:text-primary cursor-pointer"
                        >
                          <span class="material-symbols-outlined text-[12px]">
                            {copiedArnId === conn.id ? 'check' : 'content_copy'}
                          </span>
                          <code class="truncate font-mono">{profileArn}</code>
                        </button>
                      {/if}
                    </div>
                  {/if}
                </div>
              </div>

              <div class="flex shrink-0 items-center gap-1">
                {#if conn.provider === 'codex'}
                  {@const resetCreditCount = getCodexResetCreditCount(quota)}
                  <button
                    type="button"
                    disabled={isLoading || rowBusy || resetCreditConsuming}
                    onclick={() => openResetCredits(conn)}
                    aria-label="Redeem a Codex reset credit"
                    title={resetCreditCount > 0
                      ? `Redeem a Codex reset credit (${resetCreditCount} available)`
                      : 'Check Codex reset credits'}
                    class="flex h-8 min-w-10 items-center justify-center gap-1 rounded-lg border px-2 text-[11px] font-medium tabular-nums transition-colors disabled:cursor-not-allowed disabled:opacity-60 {resetCreditCount > 0 ? 'border-primary/30 bg-primary/5 text-primary hover:bg-primary/10' : 'border-border-subtle bg-surface-2 text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[15px]">restart_alt</span>
                    <span>{resetCreditCount}</span>
                  </button>
                {/if}

                {#if conn.provider === 'glm'}
                  {@const resetCardsObj = (quota?.raw as { resetCards?: { availableCount?: number } } | undefined)?.resetCards}
                  {@const resetCardCount = resetCardsObj?.availableCount ?? 0}
                  <button
                    type="button"
                    disabled={isLoading || rowBusy || glmResetCardConsuming}
                    onclick={() => openGlmResetCards(conn)}
                    aria-label="Redeem a GLM reset card"
                    title={resetCardCount > 0
                      ? `Redeem a GLM reset card (${resetCardCount} available)`
                      : 'Check GLM reset cards'}
                    class="flex h-8 min-w-10 items-center justify-center gap-1 rounded-lg border px-2 text-[11px] font-medium tabular-nums transition-colors disabled:cursor-not-allowed disabled:opacity-60 {resetCardCount > 0 ? 'border-primary/30 bg-primary/5 text-primary hover:bg-primary/10' : 'border-border-subtle bg-surface-2 text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[15px]">restart_alt</span>
                    <span>{resetCardCount}</span>
                  </button>
                {/if}

                {#if isMiniMaxClaimProvider(conn.provider)}
                  {@const claimStatus = minimaxClaimStatus[conn.id]}
                  {#if claimStatus?.isClaimed || claimStatus?.todayStatus === 3}
                    <span
                      class="flex h-8 min-w-10 items-center justify-center gap-1 rounded-lg border border-border-subtle bg-surface-2 px-2 text-[11px] font-medium text-text-muted"
                      title="Daily reward already claimed today"
                    >
                      <span class="material-symbols-outlined text-[15px] text-emerald-500">check_circle</span>
                      <span>Day {claimStatus?.dayNo || '—'}</span>
                    </span>
                  {:else if claimStatus?.todayStatus === 2}
                    <button
                      type="button"
                      disabled={isLoading || rowBusy || minimaxClaimingId === conn.id}
                      onclick={() => claimMiniMaxSingle(conn)}
                      aria-label="Claim MiniMax daily reward"
                      title="Claim MiniMax daily reward points (+400-1000 pts)"
                      class="flex h-8 min-w-10 items-center justify-center gap-1 rounded-lg border px-2 text-[11px] font-medium tabular-nums transition-colors disabled:cursor-not-allowed disabled:opacity-60 border-amber-500/30 bg-amber-500/10 text-amber-500 hover:bg-amber-500/20"
                    >
                      <span class="material-symbols-outlined text-[15px] {minimaxClaimingId === conn.id ? 'animate-spin' : ''}">
                        {minimaxClaimingId === conn.id ? 'sync' : 'card_giftcard'}
                      </span>
                      <span>Claim</span>
                    </button>
                  {:else if minimaxClaimStatusInFlight.has(conn.id)}
                    <span
                      class="flex h-8 min-w-10 items-center justify-center gap-1 rounded-lg border border-border-subtle bg-surface-2 px-2 text-[11px] font-medium text-text-muted"
                      title="Checking daily claim status..."
                    >
                      <span class="material-symbols-outlined text-[15px] animate-spin">sync</span>
                    </span>
                  {/if}
                {/if}

                {#if (conn.provider === 'claude' || conn.provider === 'codex') && normalizeAuthType(conn.authType) === 'oauth'}
                  {@const isAutoPingActive = autoPingMaps[conn.provider]?.[conn.id] === true}
                  {@const hasSchedule =
                    (autoPingSchedules[conn.provider]?.[conn.id] as { enabled?: boolean } | undefined)
                      ?.enabled === true}
                  <button
                    type="button"
                    onclick={() => toggleAutoPing(conn.id, conn.provider, !isAutoPingActive)}
                    title={AUTO_PING_TOOLTIPS[conn.provider]}
                    aria-label="Toggle auto-ping"
                    class="flex h-8 w-8 items-center justify-center rounded-lg transition-colors hover:bg-surface-3 cursor-pointer {isAutoPingActive ? 'text-primary' : 'text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[18px]">bolt</span>
                  </button>
                  <button
                    type="button"
                    onclick={() => (autoPingEditing = conn)}
                    title="Auto-ping schedule"
                    aria-label="Configure auto-ping schedule"
                    class="flex h-8 w-8 items-center justify-center rounded-lg transition-colors hover:bg-surface-3 cursor-pointer {hasSchedule
                      ? 'text-primary'
                      : 'text-text-muted'}"
                  >
                    <span class="material-symbols-outlined text-[18px]">schedule</span>
                  </button>
                {/if}

                <!-- Refresh quota -->
                <button
                  type="button"
                  onclick={() => refreshProvider(conn.id, conn.provider)}
                  disabled={isLoading || rowBusy}
                  aria-label="Refresh quota"
                  title="Refresh quota"
                  class="flex h-8 w-8 items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:opacity-50 cursor-pointer"
                >
                  <span
                    class="material-symbols-outlined text-[18px] {isLoading
                      ? 'animate-spin'
                      : ''}">refresh</span
                  >
                </button>

                <!-- Reset cooldown -->
                {#if isActiveConn(conn)}
                  <button
                    type="button"
                    onclick={() => resetCooldownFor(conn)}
                    disabled={rowBusy}
                    aria-label="Reset cooldown"
                    title="Reset cooldown & model locks"
                    class="flex h-8 w-8 cursor-pointer items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-surface-3 hover:text-text-main disabled:opacity-50"
                  >
                    <span class="material-symbols-outlined text-[18px]">lock_reset</span>
                  </button>
                {/if}

                <!-- Edit connection -->
                <button
                  type="button"
                  onclick={() => openEditModal(conn)}
                  disabled={rowBusy}
                  aria-label="Edit connection"
                  title="Edit connection"
                  class="flex h-8 w-8 items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-surface-3 hover:text-primary disabled:opacity-50 cursor-pointer"
                >
                  <span class="material-symbols-outlined text-[18px]">edit</span>
                </button>

                <!-- Delete connection -->
                <button
                  type="button"
                  onclick={() => handleDeleteConnection(conn.id)}
                  disabled={rowBusy}
                  aria-label="Delete connection"
                  title="Delete connection"
                  class="flex h-8 w-8 items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-red-500/10 hover:text-red-500 disabled:opacity-50 cursor-pointer"
                >
                  <span
                    class="material-symbols-outlined text-[18px] {deletingId === conn.id
                      ? 'animate-pulse'
                      : ''}">delete</span
                  >
                </button>

                <div
                  class="inline-flex items-center pl-0.5"
                  title={isActive ? 'Disable connection' : 'Enable connection'}
                >
                  <Toggle
                    size="sm"
                    checked={isActive}
                    disabled={rowBusy}
                    onChange={(nextActive) => handleToggleConnectionActive(conn.id, nextActive)}
                  />
                </div>
              </div>
            </div>
          </div>

          <!-- Card body: quota rows -->
          <div class="px-2 py-1.5">
            {#if isValidationFlagged(conn)}
              <!-- Verification strip: shown for every flagged card,
              independent of which body branch renders below (quota
              rows included). The control is the check itself until a
              test mints a fresh URL, then it swaps to that link —
              the same shape as the provider detail row. -->
              <div
                class="mb-1.5 flex items-center justify-between gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-2.5 py-2"
              >
                <span
                  class="inline-flex items-center gap-1 text-[11px] font-semibold text-amber-600 dark:text-amber-400"
                >
                  <span class="material-symbols-outlined text-[14px]">gpp_maybe</span>
                  needs verification
                </span>
                {#if freshVerifyUrlByConn[conn.id]}
                  <a
                    href={freshVerifyUrlByConn[conn.id]}
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded bg-blue-600 hover:bg-blue-500 text-white text-xs font-semibold shadow-sm transition-colors"
                  >
                    <span>Verifikasi Akun</span>
                    <span class="material-symbols-outlined text-sm">open_in_new</span>
                  </a>
                {:else}
                  <button
                    type="button"
                    onclick={() => checkVerification(conn)}
                    disabled={checkingVerificationId === conn.id}
                    class="inline-flex items-center gap-1.5 px-3 py-1.5 rounded bg-blue-600 hover:bg-blue-500 text-white text-xs font-semibold shadow-sm transition-colors disabled:opacity-50 cursor-pointer"
                  >
                    <span>Verifikasi Akun</span>
                    <span
                      class="material-symbols-outlined text-sm {checkingVerificationId ===
                      conn.id
                        ? 'animate-spin'
                        : ''}"
                      >{checkingVerificationId === conn.id
                        ? 'progress_activity'
                        : 'fact_check'}</span
                    >
                  </button>
                {/if}
              </div>
            {/if}
            {#if isLoading}
              <div class="py-5 text-center text-text-muted">
                <span class="material-symbols-outlined text-[28px] animate-spin">
                  progress_activity
                </span>
              </div>
            {:else if error}
              <div class="py-3 flex flex-col items-stretch gap-2">
                <div class="flex items-start gap-2 rounded-lg border border-red-500/25 bg-red-500/5 px-3 py-2.5">
                  <span class="material-symbols-outlined text-[16px] leading-none text-red-500 mt-px shrink-0">error</span>
                  <p class="text-xs leading-relaxed text-red-600 dark:text-red-400 break-words min-w-0">{error}</p>
                </div>
                {#if error.toLowerCase().includes('terms of service') || error.toLowerCase().includes('disabled in this account') || error.toLowerCase().includes('account disabled') || error.toLowerCase().includes('tos_violation')}
                  <a
                    href="https://forms.gle/hGzM9MEUv2azZsrb9"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex items-center justify-center gap-1.5 px-3 py-1.5 rounded bg-amber-500 hover:bg-amber-400 text-black text-xs font-semibold shadow-sm transition-colors"
                  >
                    <span>Kunjungi Form Appeal (ToS)</span>
                    <span class="material-symbols-outlined text-sm">open_in_new</span>
                  </a>
                {/if}
              </div>
            {:else if quota?.message}
              <div class="py-3 flex flex-col items-stretch gap-2">
                <div class="flex items-start gap-2 rounded-lg border border-border bg-surface-2/60 px-3 py-2.5">
                  <span class="material-symbols-outlined text-[16px] leading-none text-text-muted mt-px shrink-0">info</span>
                  <p class="text-xs leading-relaxed text-text-muted break-words min-w-0">{quota.message}</p>
                </div>
                {#if quota.message.toLowerCase().includes('terms of service') || quota.message.toLowerCase().includes('disabled in this account') || quota.message.toLowerCase().includes('account disabled') || quota.message.toLowerCase().includes('tos_violation')}
                  <a
                    href="https://forms.gle/hGzM9MEUv2azZsrb9"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex items-center justify-center gap-1.5 px-3 py-1.5 rounded bg-amber-500 hover:bg-amber-400 text-black text-xs font-semibold shadow-sm transition-colors"
                  >
                    <span>Kunjungi Form Appeal (ToS)</span>
                    <span class="material-symbols-outlined text-sm">open_in_new</span>
                  </a>
                {/if}
              </div>
            {:else}
              <QuotaTable
                quotas={visibleQuotas}
                provider={conn.provider}
                compact
                sortMode={conn.provider === 'codex' && quotaSortMode !== 'default'
                  ? (quotaSortMode as 'remaining-asc' | 'remaining-desc')
                  : 'default'}
                showSortLabel={conn.provider === 'codex' && quotaSortMode !== 'default'}
                onHideQuota={(quotaRow) => handleHideQuota(conn.provider, quotaRow)}
              />
              {#if visibleQuotas.length === 0 && rawQuotas.length === 0}
                <div class="py-3 text-center text-xs text-text-muted">
                  {#if quota === undefined && !error}
                    Belum dibaca — klik Refresh kuota untuk memuat.
                  {:else if error}
                    Gagal membaca kuota: {error}
                  {:else}
                    Account active. No quota limits tracked.
                  {/if}
                </div>
              {/if}
            {/if}

            {#if hiddenQuotaRows.length > 0}
              <div
                class="mt-2 flex min-w-0 items-center gap-1 border-t border-border-subtle/60 pt-2 text-[10px] text-text-muted"
              >
                <span class="material-symbols-outlined shrink-0 text-[14px]">visibility_off</span>
                <span class="shrink-0">Hidden:</span>
                <div
                  class="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto whitespace-nowrap pb-2"
                >
                  {#each hiddenQuotaRows as quotaRow (getQuotaVisibilityKey(quotaRow))}
                    <button
                      type="button"
                      onclick={() => handleShowQuota(conn.provider, quotaRow)}
                      class="shrink-0 rounded-md border border-border-subtle px-1.5 py-0.5 transition-colors hover:bg-surface-3 hover:text-text-main"
                      title="Show this quota row"
                    >
                      {quotaRow.name}
                    </button>
                  {/each}
                </div>
              </div>
            {/if}
          </div>
        </div>
      {/each}
    </div>

    <!-- Pagination footer -->
    <div class="rounded-xl border border-border-subtle bg-surface-2/60 px-3 py-2">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <span class="text-xs text-text-muted">{connectionsPageSummary}</span>
        <div class="flex flex-wrap items-center gap-2">
          <select
            value={isCustomPageSize ? 'custom' : String(pageSize)}
            onchange={(e) => {
              const nextValue = (e.currentTarget as HTMLSelectElement).value
              if (nextValue === 'custom') return
              const nextPageSize = Number.parseInt(nextValue, 10)
              if (Number.isFinite(nextPageSize)) handlePageSizeChange(nextPageSize)
            }}
            class="h-8 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
            aria-label="Accounts per page"
          >
            {#each ACCOUNT_PAGE_SIZE_OPTIONS as option (option)}
              <option value={String(option)}>{option} / page</option>
            {/each}
            <option value="custom">Custom</option>
          </select>
          <input
            type="number"
            min="1"
            max={String(ACCOUNT_PAGE_SIZE_MAX)}
            inputmode="numeric"
            bind:value={customPageSizeInput}
            onblur={commitCustomPageSize}
            onkeydown={handleCustomPageSizeKeydown}
            class="h-8 w-20 rounded-lg border border-border-subtle bg-surface-2 px-2 text-xs text-text-main outline-none transition-colors hover:bg-surface-3"
            aria-label="Custom accounts per page"
            placeholder="Custom"
          />
          <span class="text-xs text-text-muted">
            Page {pagination.page} / {pagination.totalPages}
          </span>
        </div>
        <div class="flex items-center gap-1.5">
          <button
            type="button"
            onclick={() => (page = 1)}
            disabled={pagination.page <= 1 || connectionsLoading || refreshingAll}
            class="flex h-8 items-center rounded-lg border border-border-subtle px-3 text-xs text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
          >
            First Page
          </button>
          <button
            type="button"
            onclick={() => (page = Math.max(1, page - 1))}
            disabled={pagination.page <= 1 || connectionsLoading || refreshingAll}
            aria-label="Previous accounts page"
            class="flex h-8 w-8 items-center justify-center rounded-lg border border-border-subtle text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
          >
            <span class="material-symbols-outlined text-[16px]">chevron_left</span>
          </button>
          <button
            type="button"
            onclick={() => (page = Math.min(pagination.totalPages, page + 1))}
            disabled={pagination.page >= pagination.totalPages || connectionsLoading || refreshingAll}
            aria-label="Next accounts page"
            class="flex h-8 w-8 items-center justify-center rounded-lg border border-border-subtle text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
          >
            <span class="material-symbols-outlined text-[16px]">chevron_right</span>
          </button>
          <button
            type="button"
            onclick={() => (page = pagination.totalPages)}
            disabled={pagination.page >= pagination.totalPages || connectionsLoading || refreshingAll}
            class="flex h-8 items-center rounded-lg border border-border-subtle px-3 text-xs text-text-main transition-colors hover:bg-surface-3 disabled:cursor-not-allowed disabled:opacity-40"
          >
            Last Page
          </button>
        </div>
      </div>
    </div>
  {/if}
</div>

{#if editingConnection}
  <EditConnectionModal
    connection={editingConnection}
    onClose={() => (editingConnection = null)}
    onSave={saveEditingConnection}
    onSaveError={(message) => alert(message)}
    testLabel="Test"
  />
{/if}

{#if autoPingEditing}
  <AutoPingScheduleModal
    open
    connectionName={autoPingEditing.name ?? undefined}
    reactive={autoPingMaps[autoPingEditing.provider as 'claude' | 'codex']?.[autoPingEditing.id] ===
      true}
    schedule={(autoPingSchedules[autoPingEditing.provider as 'claude' | 'codex']?.[
      autoPingEditing.id
    ] as AutoPingSchedule | null) ?? null}
    timezone={localTimezone}
    onClose={() => (autoPingEditing = null)}
    onSave={saveAutoPingSchedule}
  />
{/if}

{#if resetCreditConn}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50"
      onclick={closeResetCredits}
      role="presentation"
    ></div>
    <div class="relative w-full max-w-md bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-elev)] p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">Redeem a reset credit</h2>
        <button
          type="button"
          onclick={closeResetCredits}
          disabled={resetCreditConsuming}
          class="text-text-muted hover:text-text-main transition-colors disabled:opacity-50 cursor-pointer"
          aria-label="Close"
        >
          <span class="material-symbols-outlined">close</span>
        </button>
      </div>

      {#if resetCreditConfirming && resetCreditPending}
        <div class="rounded-lg border border-amber-500/30 bg-amber-500/10 p-4">
          <div class="flex items-start gap-3">
            <span class="material-symbols-outlined text-amber-500">warning</span>
            <div class="min-w-0">
              <p class="font-semibold text-text-main">Redeem this reset credit?</p>
              <p class="mt-1 text-sm text-text-muted">{getResetCreditConfirmation(resetCreditPending)}</p>
            </div>
          </div>
        </div>
        <div class="mt-3 rounded-lg border border-border-subtle px-3 py-2.5">
          <p class="text-sm font-medium text-text-main">{getResetCreditWindowTitle(resetCreditPending)}</p>
          {#if getCodexResetCreditExpiryLabel(resetCreditPending.expiresAt).relative}
            <p class="mt-0.5 text-[11px] text-text-muted">
              Expires in {getCodexResetCreditExpiryLabel(resetCreditPending.expiresAt).relative}
            </p>
          {/if}
        </div>
        {#if resetCreditError}
          <p class="mt-3 text-xs text-red-500">{resetCreditError}</p>
        {/if}
      {:else}
      <p class="text-xs text-text-muted mb-4">
        Redeeming a credit resets the Codex usage window immediately instead of waiting for the
        countdown to run out.
      </p>

      {#if resetCreditLoading}
        <p class="text-sm text-text-muted py-4 text-center">Loading reset credits…</p>
      {:else if resetCreditError && resetCreditList.length === 0}
        <p class="text-sm text-red-500 py-4 text-center">{resetCreditError}</p>
      {:else if resetCreditList.length === 0 && resetCreditCount > 0}
        <p class="text-sm text-text-muted py-4 text-center">
          Credit details are currently unavailable. Refresh and try again.
        </p>
      {:else if resetCreditList.length === 0}
        <p class="text-sm text-text-muted py-4 text-center">No reset credits are available on this account.</p>
      {:else}
        <div class="space-y-2 max-h-64 overflow-y-auto">
          {#each resetCreditList as credit, index (credit.selectionToken)}
            <div
              class="flex flex-col gap-3 rounded-lg border px-3 py-2.5 sm:flex-row sm:items-center {resetCreditSelected ===
              credit.selectionToken
                ? 'border-primary/40 bg-primary/5'
                : 'border-border-subtle'}"
            >
              <span class="min-w-0 flex-1">
                <span class="block text-sm font-medium text-text-main">
                  {getResetCreditWindowTitle(credit)}
                  {#if index === 0}
                    <span class="ml-1 text-[10px] font-semibold text-primary">recommended</span>
                  {/if}
                </span>
                {#if getCodexResetCreditExpiryLabel(credit.expiresAt).relative}
                  <span class="block text-[11px] text-text-muted">
                    Expires in {getCodexResetCreditExpiryLabel(credit.expiresAt).relative} · {getCodexResetCreditExpiryLabel(credit.expiresAt).absolute}
                  </span>
                {:else}
                  <span class="block text-[11px] text-text-muted">No expiry date</span>
                {/if}
                {#if credit.description}
                  <span class="block text-[11px] text-text-subtle mt-0.5">{credit.description}</span>
                {/if}
              </span>
              <button
                type="button"
                onclick={() => requestResetCredit(credit)}
                disabled={resetCreditConsuming}
                class="shrink-0 px-2.5 py-1.5 rounded-lg bg-primary text-[11px] font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
              >
                Redeem
              </button>
            </div>
          {/each}
        </div>

        {#if resetCreditError}
          <p class="mt-3 text-xs text-red-500">{resetCreditError}</p>
        {/if}
      {/if}
      {/if}

      <div class="flex justify-end gap-2 mt-5">
        {#if resetCreditConfirming && resetCreditPending}
          <button
            type="button"
            onclick={backToResetCreditList}
            disabled={resetCreditConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Back
          </button>
          <button
            type="button"
            onclick={confirmResetCredit}
            disabled={resetCreditConsuming}
            class="px-3 py-2 rounded-lg bg-primary text-xs font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
          >
            {resetCreditConsuming ? 'Redeeming…' : 'Redeem credit'}
          </button>
        {:else}
          <button
            type="button"
            onclick={closeResetCredits}
            disabled={resetCreditConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Close
          </button>
        {/if}
      </div>
    </div>
  </div>
{/if}

{#if glmResetCardConn}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50"
      onclick={closeGlmResetCards}
      role="presentation"
    ></div>
    <div class="relative w-full max-w-md bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-elev)] p-6">
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle mb-4">
        <h2 class="text-lg font-semibold text-text-main">Redeem a GLM reset card</h2>
        <button
          type="button"
          onclick={closeGlmResetCards}
          disabled={glmResetCardConsuming}
          class="text-text-muted hover:text-text-main transition-colors disabled:opacity-50 cursor-pointer"
          aria-label="Close"
        >
          <span class="material-symbols-outlined">close</span>
        </button>
      </div>

      {#if glmResetCardConfirming && glmResetCardPending}
        <div class="rounded-lg border border-amber-500/30 bg-amber-500/10 p-4">
          <div class="flex items-start gap-3">
            <span class="material-symbols-outlined text-amber-500">warning</span>
            <div class="min-w-0">
              <p class="font-semibold text-text-main">Redeem this reset card?</p>
              <p class="mt-1 text-sm text-text-muted">
                This will immediately reset your GLM quota window. The card will be consumed permanently.
              </p>
            </div>
          </div>
        </div>
        <div class="mt-3 rounded-lg border border-border-subtle px-3 py-2.5">
          <p class="text-sm font-medium text-text-main">
            {glmResetCardPending.type === 'FIVE_HOUR' ? '5-Hour Reset' : 'Weekly Reset'}
          </p>
          <p class="mt-0.5 text-[11px] text-text-muted">
            Expires {new Date(glmResetCardPending.expiresAt).toLocaleString()}
          </p>
        </div>
        {#if glmResetCardError}
          <p class="mt-3 text-xs text-red-500">{glmResetCardError}</p>
        {/if}
      {:else}
      <p class="text-xs text-text-muted mb-4">
        Redeeming a card resets the GLM usage window immediately instead of waiting for the
        countdown to run out. FIVE_HOUR cards reset the 5-hour window; WEEK cards reset the weekly quota.
      </p>

      {#if glmResetCardLoading}
        <p class="text-sm text-text-muted py-4 text-center">Loading reset cards…</p>
      {:else if glmResetCardError && glmResetCardList.length === 0}
        <p class="text-sm text-red-500 py-4 text-center">{glmResetCardError}</p>
      {:else if glmResetCardList.length === 0 && glmResetCardCount > 0}
        <p class="text-sm text-text-muted py-4 text-center">
          Card details are currently unavailable. Refresh and try again.
        </p>
      {:else if glmResetCardList.length === 0}
        <p class="text-sm text-text-muted py-4 text-center">No reset cards are available on this account.</p>
      {:else}
        <div class="space-y-2 max-h-64 overflow-y-auto">
          {#each glmResetCardList as credit, index (credit.recordId)}
            <div
              class="flex flex-col gap-3 rounded-lg border px-3 py-2.5 sm:flex-row sm:items-center {glmResetCardSelected ===
              credit.recordId
                ? 'border-primary/40 bg-primary/5'
                : 'border-border-subtle'}"
            >
              <span class="min-w-0 flex-1">
                <span class="block text-sm font-medium text-text-main">
                  {credit.type === 'FIVE_HOUR' ? '5-Hour Reset' : 'Weekly Reset'}
                  {#if index === 0}
                    <span class="ml-1 text-[10px] font-semibold text-primary">recommended</span>
                  {/if}
                </span>
                <span class="block text-[11px] text-text-muted">
                  Expires {new Date(credit.expiresAt).toLocaleString()}
                </span>
              </span>
              <button
                type="button"
                onclick={() => requestGlmResetCard(credit)}
                disabled={glmResetCardConsuming}
                class="shrink-0 px-2.5 py-1.5 rounded-lg bg-primary text-[11px] font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
              >
                Redeem
              </button>
            </div>
          {/each}
        </div>

        {#if glmResetCardError}
          <p class="mt-3 text-xs text-red-500">{glmResetCardError}</p>
        {/if}
      {/if}
      {/if}

      <div class="flex justify-end gap-2 mt-5">
        {#if glmResetCardConfirming && glmResetCardPending}
          <button
            type="button"
            onclick={backToGlmResetCardList}
            disabled={glmResetCardConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Back
          </button>
          <button
            type="button"
            onclick={confirmGlmResetCard}
            disabled={glmResetCardConsuming}
            class="px-3 py-2 rounded-lg bg-primary text-xs font-semibold text-white hover:bg-primary-hover transition-colors disabled:opacity-50 cursor-pointer"
          >
            {glmResetCardConsuming ? 'Redeeming…' : 'Redeem card'}
          </button>
        {:else}
          <button
            type="button"
            onclick={closeGlmResetCards}
            disabled={glmResetCardConsuming}
            class="px-3 py-2 rounded-lg border border-border text-xs font-semibold text-text-main hover:bg-surface-2 transition-colors disabled:opacity-50 cursor-pointer"
          >
            Close
          </button>
        {/if}
      </div>
    </div>
  </div>
{/if}
