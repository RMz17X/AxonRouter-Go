<script lang="ts">
  // Port of upstream src/app/(dashboard)/dashboard/providers/[id]/AddApiKeyModal.js
  // Single/Bulk add, credential label per provider, Check (validate) button,
  // Priority + Proxy Pool, provider-specific sub-forms (Azure, Cloudflare
  // Workers AI, Ollama host, Region) and Save/Cancel footer.
  import Button from '../../lib/ui/Button.svelte'
  import { api, type CreateConnectionPayload, type ProxyPool } from '../../api/client'
  import { PROVIDER_CATALOG } from '../../lib/providers'
  import { normalizeAuthType } from '../../lib/authTypes'
  import {
    planBulkAdd,
    isJsonAccountPayload,
    looksLikeJsonPayload,
    supportsJwtBulkImport,
  } from '../../lib/bulk-add'
  import { deriveProxyGroups, deriveProxyTypes, parseProxyTargetParts } from '../../lib/proxyBindings'

  interface Props {
    isOpen: boolean
    providerId?: string
    providerName?: string
    /** Custom OpenAI/Anthropic-compatible node — asks for a default model. */
    isCompatible?: boolean
    isAnthropic?: boolean
    /** Names of already saved connections, so bulk auto-naming never collides. */
    existingNames?: string[]
    proxyPools?: ProxyPool[]
    /** Save error reported by the parent. */
    error?: string
    onClose: () => void
    onSubmit: (payload: CreateConnectionPayload) => Promise<void> | void
    onBulkDone?: () => void
  }

  let {
    isOpen,
    providerId = '',
    providerName = '',
    isCompatible = false,
    isAnthropic = false,
    existingNames = [],
    proxyPools = [],
    error = '',
    onClose,
    onSubmit,
    onBulkDone,
  }: Props = $props()

  const NONE_PROXY_POOL_VALUE = '__none__'
  const BULK_PLACEHOLDER = 'name1|sk-key1\nname2|sk-key2\nsk-key-only-auto-named'

  const availableProxyGroups = $derived(deriveProxyGroups(proxyPools))

  const availableProxyTypes = $derived(deriveProxyTypes(proxyPools))

  // Field styling mirrors upstream shared Input/Select (bg-surface-2, rounded 10px).
  const labelCls = 'block text-sm font-medium text-text-main mb-1.5'
  const inputCls =
    'w-full py-2.5 px-3 text-sm text-text-main bg-surface-2 rounded-brand border border-transparent placeholder:text-text-muted/70 focus:outline-none focus:ring-2 focus:ring-brand-500/30 focus:border-brand-500/40 transition-all duration-150 ease-out'
  const selectWrapCls = 'relative'
  const selectCls =
    'w-full py-2.5 px-3 pr-10 text-sm text-text-main bg-surface-2 border border-transparent rounded-brand appearance-none focus:outline-none focus:ring-2 focus:ring-brand-500/30 focus:border-brand-500/40 transition-all duration-150'

  // Provider-specific branches (upstream AddApiKeyModal).
  let catalogItem = $derived(PROVIDER_CATALOG.find((p) => p.id === providerId))
  let providerAuthType = $derived(catalogItem?.authType || '')
  let providerAuthHint = $derived(catalogItem?.authHint || '')
  let providerWebsite = $derived(catalogItem?.website || '')
  let isOllamaLocal = $derived(providerId === 'ollama-local')
  // The self-hosted bridges (croli, lebrel) live wherever the operator runs
  // them: the connection needs the bridge's host:port beside its key, exactly
  // like Ollama Local's host field — the same providerSpecificData.baseUrl
  // shape the resolver reads.
  let isCroli = $derived(providerId === 'croli')
  let isLebrel = $derived(providerId === 'lebrel')
  let isBridgeProvider = $derived(isCroli || isLebrel)
  // The kind of credential this provider takes, read from the taxonomy: the
  // registry declares "sessions" for the browser-login providers and for
  // lebrel, and the old string comparison against 'cookie' matched none of
  // them once the spelling changed.
  let providerAuthKind = $derived(normalizeAuthType(providerAuthType))
  // The provider holds browser sessions. This is what the taxonomy says, and
  // it is what decides what the connection stores.
  let isSessionProvider = $derived(providerAuthKind === 'sessions')
  // The credential FIELD holds a pasted session cookie. The self-hosted
  // bridges are the one exception: a bridge asks for the bridge's own key,
  // not a cookie — the session lives behind the bridge, not in the
  // connection.
  let isCookie = $derived(
    (isSessionProvider || catalogItem?.category === 'webCookie') && !isBridgeProvider
  )
  // The authType to submit. 'cookie' is the stored spelling the probe
  // dispatcher and the web executors branch on, so a session provider must
  // never submit 'apikey' — that is what put a lebrel session account on the
  // API-key path, and what made its row read "API Key" beside a session
  // credential.
  //
  // Note that the stored kind and the credential FIELD are two different
  // things for a bridge: the bridge's own key is a key, but the provider
  // behind it holds sessions, and the row is labelled by the provider.
  let connectionAuthType = $derived(
    isCompatible ? 'compatible' : isSessionProvider ? 'cookie' : 'apikey'
  )
  let formCroliBridgeUrl = $state('')
  // Lebrel has two modes: an external bridge the operator runs, or the
  // gateway holding the session accounts itself. The native mode needs an
  // account file rather than a key, so the form branches on it.
  let lebrelMode = $state<'bridge' | 'native'>('bridge')
  let isLebrelNative = $derived(isLebrel && lebrelMode === 'native')
  let lebrelAccountsText = $state('')
  let isXaiApiKey = $derived(providerId === 'xai' && !isCookie)
  let isAzure = $derived(providerId === 'azure')
  let isCloudflareAi = $derived(providerId === 'cloudflare-ai')
  // Gate on the catalog flag, not the provider id: keying off `providerId === 'bedrock'`
  // silently left every later AWS entry with no way to enter a profile at all.
  let usesAwsCredentialForm = $derived(catalogItem?.credentialForm === 'aws')
  let providerRegions = $derived(catalogItem?.regions || null)

  // DeepSeek's credential is a userToken, not a cookie, so it gets its own
  // label — the field holds a token and calling it a cookie would send the
  // operator to the wrong place in DevTools.
  let isDeepSeekWeb = $derived(providerId === 'deepseek-web')
  let credentialLabel = $derived(
    isDeepSeekWeb
      ? 'User Token'
      : isCookie
        ? 'Cookie Value'
        : providerId === 'qoder'
          ? 'Personal Access Token (PAT)'
          : 'API Key'
  )
  let credentialPlaceholder = $derived(
    isDeepSeekWeb
      ? 'the userToken from chat.deepseek.com localStorage'
      : isCookie
        ? providerId === 'grok-web'
          ? 'sso=xxxxx... or just the raw value'
          : providerId === 'gemini-web'
            ? '__Secure-1PSID=...; __Secure-1PSIDTS=...'
            : 'eyJhbGciOi...'
        : isXaiApiKey
          ? 'xai-...'
          : providerId === 'qoder'
            ? 'pt-...'
            : usesAwsCredentialForm
              ? 'AWS secret access key'
              : ''
  )
  let modalTitle = $derived(`Add ${providerName || providerId} ${credentialLabel}`)

  // Form state (single mode)
  let mode = $state<'single' | 'bulk'>('single')
  let formName = $state('')
  let formApiKey = $state('')
  let formDefaultModel = $state('')
  let formPriority = $state(1)
  // '' is the provider default (stored as null); NONE_PROXY_POOL_VALUE is an
  // explicit direct choice and is stored as-is, matching how the provider
  // page's per-connection picker reads providerSpecificData.proxyPoolId.
  let formProxyPoolId = $state('')
  // Multi-group mode for the proxy picker: the checkbox selection lives
  // here and is mirrored into formProxyPoolId as the combined selector
  // "group:A,group:B", so the submit payload is unchanged. One checked
  // group stores exactly the single-group value "group:A".
  let formProxyGroups = $state<string[]>([])
  let formProxyMultiGroup = $state(false)
  let formOllamaHostUrl = $state('')
  let azureData = $state({
    azureEndpoint: '',
    apiVersion: '2024-10-01-preview',
    deployment: '',
    organization: '',
  })
  let cloudflareAccountId = $state('')
  let region = $state('')
  // The AWS region lives here rather than in the shared `region` state: it is a
  // credential-scoped setting, not one of the catalog's fixed region choices, and the
  // AWS form has to keep working for a provider that declares no `regions` list.
  let awsData = $state({ accessKeyId: '', sessionToken: '', profile: '', region: '' })
  // In profile/SSO mode the connection carries no API key at all — the credential lives
  // in the local AWS config. Declared after awsData so the dependency is real rather
  // than a forward reference.
  let apiKeyOptionalWith = $derived(catalogItem?.apiKeyOptionalWith || '')
  let credentialIsOptional = $derived(apiKeyOptionalWith === 'profile' && awsData.profile.trim())

  let validating = $state(false)
  let validation = $state<'success' | 'failed' | null>(null)
  /** Set when the backend has no probe for this provider — no Valid/Invalid claim. */
  let validationNote = $state('')
  let saving = $state(false)
  /** The throwaway-browser sign-in is running, or its outcome. */
  let browserLogin = $state<'running' | 'done' | 'failed' | null>(null)
  let browserLoginNote = $state('')
  /** The session read out of a browser that was already signed in. */
  let chromeImport = $state<'running' | 'done' | 'failed' | null>(null)
  let chromeImportNote = $state('')
  /** The site's own session cookie, for the providers whose WAF reads one. */
  let formDeepSeekCookie = $state('')

  // Bulk state
  let bulkText = $state('')
  let bulkResult = $state<{ success: number; failed: number; skipped?: number } | null>(null)
  let bulkError = $state('')
  // The native Lebrel import has its own endpoint, so its failure is its
  // own: the parent's `error` prop belongs to the ordinary key path.
  let lebrelImportError = $state('')
  let lebrelImportResult = $state<{ accounts: number; skippedNoSession: number } | null>(null)
  // CodeBuddy-family providers route JSON account payloads in the bulk
  // tab to the bulk-jwt endpoint instead of the per-key plan (upstream
  // AddApiKeyModal): an account export is not a list of API keys.
  let isJwtBulkProvider = $derived(supportsJwtBulkImport(providerId))

  let bulkPlaceholder = $derived(
    isCloudflareAi
      ? 'name1|sk-key1|acc123456\nname2|sk-key2|def789012\nsk-key-only-auto-named'
      : providerId === 'qoder'
        ? 'name1|pt-xxxxx\nname2|pt-yyyyy\npt-only-auto-named'
        : BULK_PLACEHOLDER
  )

  $effect(() => {
    if (isOpen) {
      resetForm()
    }
  })

  // Upstream Modal parity: Escape closes, overlay click closes (see markup below).
  $effect(() => {
    if (!isOpen || typeof window === 'undefined') return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  })

  function syncProxyMultiGroup() {
    // Picker order, so the stored selector is stable across toggles.
    const ordered = availableProxyGroups.map((g) => g.name).filter((n) => formProxyGroups.includes(n))
    formProxyPoolId = ordered.map((n) => `group:${n}`).join(',')
  }

  function enterProxyMultiGroup() {
    formProxyGroups = parseProxyTargetParts(formProxyPoolId)
      .filter((p) => p.kind === 'group')
      .map((p) => p.name)
    formProxyMultiGroup = true
    syncProxyMultiGroup()
  }

  function exitProxyMultiGroup() {
    formProxyMultiGroup = false
    formProxyPoolId = formProxyGroups.length > 0 ? `group:${formProxyGroups[0]}` : ''
  }

  function toggleFormProxyGroup(name: string) {
    formProxyGroups = formProxyGroups.includes(name)
      ? formProxyGroups.filter((n) => n !== name)
      : [...formProxyGroups, name]
    syncProxyMultiGroup()
  }

  function resetForm() {
    mode = 'single'
    formName = ''
    formApiKey = ''
    formDefaultModel = ''
    formPriority = 1
    formProxyPoolId = ''
    formProxyGroups = []
    formProxyMultiGroup = false
    formOllamaHostUrl = ''
    formCroliBridgeUrl = ''
    azureData = { azureEndpoint: '', apiVersion: '2024-10-01-preview', deployment: '', organization: '' }
    cloudflareAccountId = ''
    region = catalogItem?.defaultRegion || catalogItem?.regions?.[0]?.id || ''
    awsData = { accessKeyId: '', sessionToken: '', profile: '', region: region }
    validating = false
    validation = null
    validationNote = ''
    saving = false
    bulkText = ''
    bulkResult = null
    bulkError = ''
    lebrelAccountsText = ''
    lebrelImportError = ''
    lebrelImportResult = null
    lebrelMode = 'bridge'
  }

  function buildProviderSpecificData(): Record<string, unknown> | undefined {
    if (isOllamaLocal && formOllamaHostUrl.trim()) {
      return { baseUrl: formOllamaHostUrl.trim() }
    }
    if (isBridgeProvider && formCroliBridgeUrl.trim()) {
      return { baseUrl: formCroliBridgeUrl.trim() }
    }
    if (isAzure) {
      return {
        azureEndpoint: azureData.azureEndpoint,
        apiVersion: azureData.apiVersion,
        deployment: azureData.deployment,
        organization: azureData.organization,
      }
    }
    if (usesAwsCredentialForm) {
      return {
        accessKeyId: awsData.accessKeyId.trim(),
        profile: awsData.profile.trim(),
        // The session token is a credential, so it is written but never echoed back to
        // the edit form. A static ASIA… key without it fails with a clear message.
        ...(awsData.sessionToken.trim() ? { sessionToken: awsData.sessionToken.trim() } : {}),
        ...(awsData.region.trim() ? { region: awsData.region.trim() } : {}),
      }
    }
    if (isCloudflareAi) {
      return { accountId: cloudflareAccountId }
    }
    if (providerRegions && region) {
      return { region }
    }
    if (providerId === 'deepseek-web' && formDeepSeekCookie.trim()) {
      // The site's own session cookie. It is a credential: the WAF reads it,
      // and the server seals it with the rest.
      return { deepSeekCookie: formDeepSeekCookie.trim() }
    }
    return undefined
  }

  /** Compatible nodes carry their pinned model as providerSpecificData.assignedModel. */
  function providerSpecificDataForSave(): Record<string, unknown> | undefined {
    const base = buildProviderSpecificData()
    const assignedModel = isCompatible ? formDefaultModel.trim() : ''
    if (!assignedModel) return base
    return { ...(base || {}), assignedModel }
  }

  async function runValidation(): Promise<boolean> {
    validating = true
    validationNote = ''
    try {
      const res = await api.validateProvider({
        provider: providerId,
        apiKey: formApiKey,
        providerSpecificData: buildProviderSpecificData(),
      })
      if (!res.supported) {
        validation = null
        validationNote = 'Auto-check is not available for this provider — the key is saved as-is.'
        return false
      }
      validation = res.valid ? 'success' : 'failed'
      validationNote = res.valid ? '' : res.error || 'Invalid API key'
      return res.valid
    } catch (err) {
      validation = 'failed'
      validationNote = err instanceof Error ? err.message : String(err)
      return false
    } finally {
      validating = false
    }
  }

  async function handleValidate() {
    await runValidation()
  }

  /**
   * Open a throwaway browser, sign in to Gemini Web there, and take the
   * session it captured.
   *
   * The browser closes and its profile is deleted as soon as the session is
   * read, so nothing is left running that could rotate the same cookies the
   * router is about to use. That is the whole reason this exists: a session
   * taken from a browser that keeps running is a session that expires, and
   * a sign-out that looks unexplained.
   */
  async function handleBrowserLogin() {
    browserLogin = 'running'
    browserLoginNote = 'A browser window is opening — sign in to Google there. It closes by itself.'
    try {
      const res = await api.geminiWebBrowserLogin()
      formApiKey = res.cookie
      browserLogin = 'done'
      browserLoginNote = 'Signed in. The cookie is filled in below — save the connection.'
      validation = null
      validationNote = ''
    } catch (err) {
      browserLogin = 'failed'
      browserLoginNote = err instanceof Error ? err.message : String(err)
    }
  }

  /**
   * Open a throwaway browser, sign in to DeepSeek Web there, and take the
   * credential it captured.
   *
   * DeepSeek's credential is two things: the userToken the API authenticates
   * with, and the site's own cookies the WAF reads. Only a real sign-in
   * issues the first, and only a browser running the WAF's JavaScript
   * challenge renews the second — so the browser sign-in is what makes
   * refreshing the credential a button instead of a DevTools ritual.
   *
   * The browser closes and its profile is deleted as soon as the credential
   * is read, so nothing is left running that could rotate the same session
   * the router is about to use.
   */
  async function handleDeepSeekBrowserLogin() {
    browserLogin = 'running'
    browserLoginNote = 'A browser window is opening — sign in to DeepSeek there. It closes by itself.'
    try {
      const res = await api.deepSeekWebBrowserLogin()
      formApiKey = res.userToken
      formDeepSeekCookie = res.cookie
      browserLogin = 'done'
      browserLoginNote = 'Signed in. The credential is filled in below — save the connection.'
      validation = null
      validationNote = ''
    } catch (err) {
      browserLogin = 'failed'
      browserLoginNote = err instanceof Error ? err.message : String(err)
    }
  }


  /**
   * Read the credential out of a browser that is already signed in to
   * DeepSeek.
   *
   * This is the convenient way in, and it is the one that matches how the
   * credential is actually held: the site keeps the API's userToken in
   * localStorage and the WAF's cookie in the cookie jar, and a browser the
   * operator is already signed in to has both.
   *
   * The trade is the one the server states: a browser that is running keeps
   * the same session the router renews, and the two cancel each other out.
   */
  async function handleDeepSeekChromeImport() {
    chromeImport = 'running'
    chromeImportNote = 'Reading the browser…'
    try {
      const res = await api.deepSeekWebImportChrome()
      formApiKey = res.userToken
      formDeepSeekCookie = res.cookie
      chromeImport = 'done'
      chromeImportNote = res.warning || 'The credential is filled in below — save the connection.'
      validation = null
      validationNote = ''
    } catch (err) {
      chromeImport = 'failed'
      chromeImportNote = err instanceof Error ? err.message : String(err)
    }
  }
  /**
   * Read the session out of a browser that is already signed in.
   *
   * This is the convenient way in, and it carries a trade the throwaway
   * browser does not: a browser that is running keeps rotating the same
   * session this router renews, and the two cancel each other out. The
   * server says so when it finds one, and the note is shown here.
   */
  async function handleChromeImport() {
    chromeImport = 'running'
    chromeImportNote = 'Reading the browser…'
    try {
      const res = await api.geminiWebImportChrome()
      formApiKey = res.cookie
      chromeImport = 'done'
      chromeImportNote = res.warning || 'The session is filled in below — save the connection.'
      validation = null
      validationNote = ''
    } catch (err) {
      chromeImport = 'failed'
      chromeImportNote = err instanceof Error ? err.message : String(err)
    }
  }

  /**
   * Save is blocked the same way upstream blocks it. The API key is required except when
   * the provider declares a `profile` stand-in and one was typed: in that mode the key
   * lives in the local AWS config and there is nothing to paste.
   */
  let saveDisabled = $derived(
    saving ||
      (!isOllamaLocal && !formName.trim()) ||
      // The native Lebrel mode has no API key: the credential is the
      // account file, so the key check does not apply to it.
      (!isLebrelNative && !credentialIsOptional && !formApiKey.trim()) ||
      (isLebrelNative && !lebrelAccountsText.trim()) ||
      (isCompatible && !formDefaultModel.trim()) ||
      (isAzure && (!azureData.azureEndpoint || !azureData.deployment || !azureData.organization)) ||
      (isCloudflareAi && !cloudflareAccountId.trim()) ||
      // Static mode needs both halves of the key pair; profile mode needs a name to
      // resolve, and the API key becomes optional there.
      (usesAwsCredentialForm &&
        (credentialIsOptional
          ? !awsData.profile.trim() || !awsData.region.trim()
          : !awsData.accessKeyId.trim() || !awsData.region.trim()))
  )

  async function handleSubmit(e: SubmitEvent) {
    e.preventDefault()
    if (saveDisabled) return
    saving = true
    try {
      // The native Lebrel mode stores a pool of session accounts, not a
      // key: it has its own endpoint, and the account file travels as
      // the bridge's own JSONL.
      if (isLebrelNative) {
        lebrelImportError = ''
        lebrelImportResult = null
        try {
          const res = await api.importLebrelAccounts({
            accounts: lebrelAccountsText,
            name: formName.trim() || undefined,
            priority: formPriority,
          })
          lebrelImportResult = { accounts: res.accounts, skippedNoSession: res.skippedNoSession }
          onBulkDone?.()
          // The connection exists now, so the modal has nothing left to
          // ask for. Closing it is the ordinary add path's behaviour.
          onClose()
        } catch (err) {
          lebrelImportError = err instanceof Error ? err.message : 'The account import failed'
        }
        return
      }
      // Validate before saving so the connection gets a real test status.
      const isValid = await runValidation()
      await onSubmit({
        provider: providerId,
        authType: connectionAuthType,
        name: formName.trim(),
        apiKey: formApiKey,
        priority: formPriority,
        proxyPoolId: formProxyPoolId === '' ? null : formProxyPoolId,
        testStatus: isValid ? 'active' : 'unknown',
        providerSpecificData: providerSpecificDataForSave(),
        ...(isCompatible ? { defaultModel: formDefaultModel.trim() } : {}),
      })
    } finally {
      saving = false
    }
  }

  async function handleBulkSubmit() {
    if (isJwtBulkProvider) {
      // JSON-shaped paste → the bulk-jwt endpoint (account JSON, JSON
      // lines, name|token lines are all parsed server-side). A paste
      // that is JSON-shaped but carries no token fields is an export in
      // the wrong shape — say so instead of storing raw JSON as a key.
      if (isJsonAccountPayload(bulkText)) {
        saving = true
        bulkResult = null
        bulkError = ''
        try {
          const res = await api.bulkImportJwt(providerId, bulkText)
          bulkResult = { success: res.success, failed: res.failed, skipped: res.skipped }
          if (res.success > 0) onBulkDone?.()
        } catch (err) {
          bulkError = err instanceof Error ? err.message : 'Bulk import failed'
        } finally {
          saving = false
        }
        return
      }
      if (looksLikeJsonPayload(bulkText)) {
        bulkError = 'This JSON has no accessToken/refreshToken. Check the account export shape.'
        return
      }
    }
    const plan = planBulkAdd(bulkText.split('\n'), existingNames, { isCloudflareAi })
    if (!plan.length) return
    saving = true
    bulkResult = null
    bulkError = ''
    let success = 0
    let failed = 0
    for (const entry of plan) {
      try {
        // Validate each key so bulk-added connections get a real status too.
        const res = await api.validateProvider({
          provider: providerId,
          apiKey: entry.apiKey,
          ...(entry.providerSpecificData ? { providerSpecificData: entry.providerSpecificData } : {}),
        })
        await api.createConnection({
          provider: providerId,
          authType: connectionAuthType,
          name: entry.name,
          apiKey: entry.apiKey,
          priority: 1,
          testStatus: res.supported && res.valid ? 'active' : 'unknown',
          ...(entry.providerSpecificData ? { providerSpecificData: entry.providerSpecificData } : {}),
        })
        success += 1
      } catch {
        failed += 1
      }
    }
    saving = false
    bulkResult = { success, failed }
    if (success > 0) onBulkDone?.()
  }
</script>

{#if isOpen}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 fade-in"
      onclick={onClose}
      role="presentation"
    ></div>
    <div class="relative w-full bg-surface border border-border rounded-brand-lg shadow-[var(--shadow-elev)] fade-in max-w-md">
      <div class="flex items-center justify-between p-2 border-b border-border">
        <div class="flex items-center">
          <h2 class="text-sm font-semibold text-text-main">
            {modalTitle}
          </h2>
        </div>
        <button
          type="button"
          onclick={onClose}
          aria-label="Close"
          class="p-1.5 rounded-sm text-text-muted hover:bg-surface-2 hover:text-text-main transition-colors cursor-pointer"
        >
          <span class="material-symbols-outlined text-[20px]">close</span>
        </button>
      </div>

      <div class="p-6 max-h-[calc(85vh-100px)] overflow-y-auto custom-scrollbar">
      <div class="flex flex-col gap-4">
        <!-- Mode switcher -->
        <div class="flex gap-2">
          <Button
            size="sm"
            variant={mode === 'single' ? 'primary' : 'ghost'}
            onclick={() => {
              mode = 'single'
              bulkResult = null
              bulkError = ''
            }}>Single</Button
          >
          <Button
            size="sm"
            variant={mode === 'bulk' ? 'primary' : 'ghost'}
            onclick={() => {
              mode = 'bulk'
              bulkResult = null
              bulkError = ''
            }}>Bulk Add</Button
          >
        </div>

        {#if mode === 'bulk'}
          <div class="flex flex-col gap-3">
            <p class="text-xs text-text-muted">
              {#if isCloudflareAi}
                One key per line. Format: <code>name|apiKey|accountId</code> or just <code>apiKey</code> (auto-named by index).
              {:else if providerId === 'qoder'}
                One PAT per line. Format: <code>name|pt-...</code> or just <code>pt-...</code> (auto-named by index).
              {:else if isJwtBulkProvider}
                Paste account JSON (object, array, or <code>{'{"accounts": [...]}'}</code> with
                <code>accessToken</code> / <code>refreshToken</code>) — it imports as JWT accounts. Plain
                <code>name|token</code> lines work too.
              {:else}
                One key per line. Format: <code>name|apiKey</code> or just <code>apiKey</code> (auto-named by index).
              {/if}
            </p>
            <textarea
              class="w-full rounded border border-accent/30 bg-sidebar p-2 text-sm font-mono resize-y min-h-[140px] text-text-main focus:outline-none focus:ring-1 focus:ring-primary"
              placeholder={bulkPlaceholder}
              bind:value={bulkText}
            ></textarea>
            {#if bulkError}
              <p class="text-sm text-red-500">{bulkError}</p>
            {/if}
            {#if bulkResult}
              <div class="text-sm font-medium {bulkResult.failed > 0 ? 'text-yellow-400' : 'text-green-400'}">
                ✓ {bulkResult.success} added{bulkResult.skipped ? `, ⊘ ${bulkResult.skipped} skipped (duplicate)` : ''}{bulkResult.failed > 0 ? `, ✗ ${bulkResult.failed} failed` : ''}
              </div>
            {/if}
            <div class="flex gap-2">
              <Button onclick={handleBulkSubmit} fullWidth disabled={saving || !bulkText.trim()}>
                {saving ? 'Adding...' : 'Add All Keys'}
              </Button>
              <Button onclick={onClose} variant="ghost" fullWidth>Cancel</Button>
            </div>
          </div>
        {:else}
          <form onsubmit={handleSubmit} class="flex flex-col gap-4">
            <div>
              <label for="connName" class={labelCls}>
                Name <span class="text-red-500">*</span>
              </label>
              <input
                id="connName"
                type="text"
                required
                bind:value={formName}
                placeholder={isOllamaLocal ? 'Ollama Local' : 'Production Key'}
                class={inputCls}
              />
            </div>

            {#if isLebrel}
              <div class="flex gap-2">
                <button
                  type="button"
                  onclick={() => (lebrelMode = 'bridge')}
                  class="flex-1 rounded-brand border px-3 py-2 text-sm transition-colors {lebrelMode === 'bridge' ? 'border-brand-500/40 bg-brand-500/10 text-brand-500' : 'border-border-subtle text-text-muted'}"
                >
                  External bridge
                </button>
                <button
                  type="button"
                  onclick={() => (lebrelMode = 'native')}
                  class="flex-1 rounded-brand border px-3 py-2 text-sm transition-colors {lebrelMode === 'native' ? 'border-brand-500/40 bg-brand-500/10 text-brand-500' : 'border-border-subtle text-text-muted'}"
                >
                  Native (session accounts)
                </button>
              </div>
              <p class="text-xs text-text-muted">
                {#if lebrelMode === 'native'}
                  The gateway talks to lebrel.ai itself. Paste the account file the bridge used — one JSON
                  object per line, each with an email and a session cookie. The free allowance is 20 chat
                  turns per account per day and resets at 00:00 UTC.
                {:else}
                  The gateway talks to a bridge you run. The bridge URL and its key are the connection's
                  credentials.
                {/if}
              </p>
            {/if}
            {#if isLebrelNative}
              <div>
                <label for="lebrelAccounts" class={labelCls}>Account file (accounts.jsonl)</label>
                <textarea
                  id="lebrelAccounts"
                  required
                  rows="6"
                  bind:value={lebrelAccountsText}
                  placeholder={'{"email":"...","cookies":{"__Secure-lebrel_identity.session_token":"..."}}'}
                  class="{inputCls} font-mono text-xs"
                ></textarea>
              </div>
              {#if lebrelImportError}
                <p class="text-sm text-red-500 break-words">{lebrelImportError}</p>
              {/if}
              {#if lebrelImportResult}
                <p class="text-xs text-text-muted">
                  Imported {lebrelImportResult.accounts}
                  {lebrelImportResult.accounts === 1 ? 'account' : 'accounts'}
                  {#if lebrelImportResult.skippedNoSession > 0}
                    — {lebrelImportResult.skippedNoSession} skipped: no session cookie, so they cannot
                    spend the free allowance.
                  {/if}
                </p>
              {/if}
            {/if}
            {#if isBridgeProvider && !isLebrelNative}
              <div class="flex gap-2">
                <div class="flex-1">
                  <label for="croliBridge" class={labelCls}>Bridge URL</label>
                  <input
                    id="croliBridge"
                    type="text"
                    required
                    bind:value={formCroliBridgeUrl}
                    placeholder={isLebrel ? 'http://127.0.0.1:8897' : 'http://127.0.0.1:8088'}
                    class="{inputCls} font-mono"
                  />
                </div>
              </div>
            {/if}
            {#if isLebrelNative}
              <!-- The native mode stores session accounts, not a key: there
                   is no credential field to show and nothing to validate. -->
            {:else if isOllamaLocal}
              <div class="flex gap-2">
                <div class="flex-1">
                  <label for="ollamaHost" class={labelCls}>Ollama Host URL</label>
                  <input
                    id="ollamaHost"
                    type="text"
                    bind:value={formOllamaHostUrl}
                    placeholder="http://localhost:11434"
                    class="{inputCls} font-mono"
                  />
                </div>
                <div class="pt-8">
                  <Button variant="secondary" onclick={handleValidate} disabled={validating || saving}>
                    {validating ? 'Checking...' : 'Check'}
                  </Button>
                </div>
              </div>
            {:else}
              <div class="flex gap-2">
                <div class="flex-1">
                  <label for="connApiKey" class={labelCls}>
                    {credentialLabel}{#if credentialIsOptional}<span class="text-text-muted text-xs font-normal"> (optional in profile mode)</span>{/if}
                  </label>
                  <input
                    id="connApiKey"
                    type={isCookie ? 'text' : 'password'}
                    required={!credentialIsOptional}
                    bind:value={formApiKey}
                    placeholder={credentialPlaceholder}
                    class="{inputCls} font-mono"
                  />
                </div>
                <div class="pt-8">
                  <Button
                    variant="secondary"
                    onclick={handleValidate}
                    disabled={!formApiKey || validating || saving}
                  >
                    {validating ? 'Checking...' : 'Check'}
                  </Button>
                </div>
              </div>
            {/if}

            {#if usesAwsCredentialForm}
              <div class="bg-sidebar/50 p-4 rounded-lg border border-accent/20 flex flex-col gap-3">
                <h3 class="font-semibold text-sm">AWS Bedrock Credentials</h3>
                <div>
                  <label for="awsAccessKeyId" class={labelCls}>Access Key ID</label>
                  <input
                    id="awsAccessKeyId"
                    type="text"
                    bind:value={awsData.accessKeyId}
                    placeholder="AKIA… / ASIA…"
                    class="{inputCls} font-mono"
                  />
                </div>
                <div>
                  <label for="awsSessionToken" class={labelCls}>Session Token</label>
                  <input
                    id="awsSessionToken"
                    type="password"
                    bind:value={awsData.sessionToken}
                    placeholder="Only for temporary (ASIA…) keys"
                    class="{inputCls} font-mono"
                  />
                </div>
                <div>
                  <label for="awsProfile" class={labelCls}>Profile</label>
                  <input
                    id="awsProfile"
                    type="text"
                    bind:value={awsData.profile}
                    placeholder="Name from ~/.aws/config"
                    class="{inputCls} font-mono"
                  />
                </div>
                <div>
                  <label for="awsRegion" class={labelCls}>Region</label>
                  <input
                    id="awsRegion"
                    type="text"
                    bind:value={awsData.region}
                    placeholder="us-east-1"
                    class="{inputCls} font-mono"
                  />
                </div>
                <p class="text-xs text-text-muted mt-2">
                  SSO / profile (recommended): fill in Profile and Region, leave the API key empty,
                  then run <code>aws sso login --profile &lt;name&gt;</code> — credentials refresh
                  automatically. Static keys: put the AWS secret access key above and the key id
                  here, adding a Session Token for temporary keys. A profile, if set, takes
                  precedence over static keys.
                </p>
              </div>
            {/if}

            {#if validation === 'success' || validation === 'failed'}
              <div class="flex items-center gap-2 -mt-2">
                <span
                  class="inline-flex items-center gap-1.5 rounded-full font-semibold px-2.5 py-1 text-xs {validation === 'success'
                    ? 'bg-green-500/10 text-green-600 dark:text-green-400'
                    : 'bg-red-500/10 text-red-600 dark:text-red-400'}"
                >
                  {validation === 'success' ? 'Valid' : 'Invalid'}
                </span>
                {#if validationNote}
                  <span class="text-xs {validation === 'success' ? 'text-text-muted' : 'text-red-500'} break-words">{validationNote}</span>
                {/if}
              </div>
            {:else if validationNote}
              <p class="text-xs text-text-muted break-words -mt-2">{validationNote}</p>
            {/if}
            {#if isXaiApiKey}
              <p class="text-xs text-text-muted">
                Use a direct xAI API key from console.x.ai. This is separate from Grok Build OAuth.
              </p>
            {/if}
            {#if isCookie && providerAuthHint}
              <p class="text-xs text-text-muted">
                {providerAuthHint}
                {#if providerWebsite}
                  {' '}
                  <a href={providerWebsite} target="_blank" rel="noopener noreferrer" class="text-primary underline">
                    Open {providerWebsite.replace(/^https?:\/\//, '')}
                  </a>
                {/if}
              </p>
            {/if}

            {#if providerId === 'gemini-web'}
              <!--
                The warning is here rather than only in the catalog hint because
                this is where the credential is pasted, and the mistake it warns
                about is the one that signs the account out.
              -->
              <div class="rounded-brand border border-warning/40 bg-warning/10 p-3">
                <p class="text-xs font-semibold text-text-main">
                  Sign in through a throwaway browser
                </p>
                <p class="text-xs text-text-muted mt-1">
                  Google rotates <span class="font-mono">__Secure-1PSIDTS</span> every few minutes, and the
                  session is bound to it. A browser that is still open keeps rotating the same session this
                  router is about to use, and the two cancel each other out — which signs the account out. The
                  button below opens a browser with a profile of its own, reads the session out of it, then
                  closes it and deletes the profile, so nothing is left running that could rotate it.
                </p>
                <div class="mt-2">
                  <Button
                    type="button"
                    variant="secondary"
                    onclick={handleBrowserLogin}
                    disabled={browserLogin === 'running'}
                  >
                    {browserLogin === 'running' ? 'Waiting for the sign-in...' : 'Open a throwaway browser'}
                  </Button>
                </div>
                {#if browserLoginNote}
                  <p
                    class="text-xs mt-2 {browserLogin === 'failed' ? 'text-red-500' : 'text-text-muted'}"
                  >
                    {browserLoginNote}
                  </p>
                {/if}
                <p class="text-xs text-text-muted mt-2">
                  No browser to open? Open an Incognito window instead, sign in, copy the whole cookie header
                  (DevTools → Application → Cookies, including
                  <span class="font-mono">__Secure-1PSIDTS</span>), then close the Incognito window
                  <span class="font-semibold">without signing out</span>.
                </p>
                <p class="text-xs text-text-muted mt-2">
                  Already signed in a browser? Read the session out of it instead — that browser is running,
                  so it keeps rotating the same session and the two will cancel each other out. Close it
                  first, or use the throwaway browser above.
                </p>
                <div class="mt-2">
                  <Button
                    type="button"
                    variant="secondary"
                    onclick={handleChromeImport}
                    disabled={chromeImport === 'running'}
                  >
                    {chromeImport === 'running' ? 'Reading the browser...' : 'Read it from an open browser'}
                  </Button>
                </div>
                {#if chromeImportNote}
                  <p
                    class="text-xs mt-2 {chromeImport === 'failed' ? 'text-red-500' : 'text-text-muted'}"
                  >
                    {chromeImportNote}
                  </p>
                {/if}
                <p class="text-xs text-text-muted mt-2">
                  To run the router without renewing anything at all, set
                  <span class="font-mono">GEMINI_WEB_ROTATION=off</span> in the environment.
                </p>
              </div>
            {/if}

            {#if providerId === 'deepseek-web'}
              <!--
                DeepSeek's credential is two halves, and only a browser can
                produce them: the userToken the API authenticates with, and
                the site's own cookies the WAF reads. The warning is here
                rather than only in the catalog hint because this is where the
                credential is pasted.
              -->
              <div class="rounded-brand border border-warning/40 bg-warning/10 p-3">
                <p class="text-xs font-semibold text-text-main">
                  Sign in through a throwaway browser
                </p>
                <p class="text-xs text-text-muted mt-1">
                  The API authenticates with a <span class="font-mono">userToken</span> that only a real
                  sign-in issues — there is no refresh token to exchange — and the site's WAF reads a cookie
                  that only a browser running its JavaScript challenge renews. The button below opens a
                  browser with a profile of its own, reads both out of it, then closes it and deletes the
                  profile, so nothing is left running that could rotate them.
                </p>
                <div class="mt-2">
                  <Button
                    type="button"
                    variant="secondary"
                    onclick={handleDeepSeekBrowserLogin}
                    disabled={browserLogin === 'running'}
                  >
                    {browserLogin === 'running' ? 'Waiting for the sign-in...' : 'Open a throwaway browser'}
                  </Button>
                </div>
                {#if browserLoginNote}
                  <p
                    class="text-xs mt-2 {browserLogin === 'failed' ? 'text-red-500' : 'text-text-muted'}"
                  >
                    {browserLoginNote}
                  </p>
                {/if}
                <p class="text-xs text-text-muted mt-2">
                  No browser to open? Open an Incognito window instead, sign in to
                  chat.deepseek.com, copy the <span class="font-mono">userToken</span> from DevTools →
                  Application → Local Storage, and copy the cookie header from DevTools → Application →
                  Cookies, then close the Incognito window
                  <span class="font-semibold">without signing out</span>.
                </p>
                <p class="text-xs text-text-muted mt-2">
                  Already signed in a browser? Read the credential out of it instead — that browser is
                  running, so it keeps the same session and the two will cancel each other out. Close it
                  first, or use the throwaway browser above.
                </p>
                <div class="mt-2">
                  <Button
                    type="button"
                    variant="secondary"
                    onclick={handleDeepSeekChromeImport}
                    disabled={chromeImport === 'running'}
                  >
                    {chromeImport === 'running' ? 'Reading the browser...' : 'Read it from an open browser'}
                  </Button>
                </div>
                {#if chromeImportNote}
                  <p
                    class="text-xs mt-2 {chromeImport === 'failed' ? 'text-red-500' : 'text-text-muted'}"
                  >
                    {chromeImportNote}
                  </p>
                {/if}
              </div>
            {/if}

            {#if providerId === 'deepseek-web'}
              <div>
                <label for="connDeepSeekCookie" class={labelCls}>
                  Session cookie <span class="text-text-muted text-xs font-normal">(the site's own)</span>
                </label>
                <input
                  id="connDeepSeekCookie"
                  type="text"
                  bind:value={formDeepSeekCookie}
                  placeholder="ds_session_id=…; aws-waf-token=…"
                  class="{inputCls} font-mono"
                />
                <p class="text-xs text-text-muted mt-1">
                  The WAF reads this cookie, so a request without it is a request the site does not
                  recognise. It is sealed with the rest of the credential.
                </p>
              </div>
            {/if}

            {#if providerRegions}
              <div>
                <label for="connRegion" class={labelCls}>Region</label>
                <div class={selectWrapCls}>
                  <select
                    id="connRegion"
                    bind:value={region}
                    class={selectCls}
                  >
                    {#each providerRegions as r (r.id)}
                      <option value={r.id}>{r.label}</option>
                    {/each}
                  </select>
                  <div class="absolute inset-y-0 right-0 flex items-center pr-3 pointer-events-none text-text-muted">
                    <span class="material-symbols-outlined text-[20px]">expand_more</span>
                  </div>
                </div>
              </div>
            {/if}

            {#if isCompatible}
              <div>
                <label for="connDefaultModel" class={labelCls}>
                  Default Model <span class="text-red-500">*</span>
                </label>
                <input
                  id="connDefaultModel"
                  type="text"
                  bind:value={formDefaultModel}
                  placeholder={isAnthropic ? 'claude-3-5-sonnet-latest' : 'gpt-4o-mini'}
                  class="{inputCls} font-mono"
                />
              </div>
            {/if}

            {#if isOllamaLocal}
              <p class="text-xs text-text-muted">
                Leave blank to use <code>http://localhost:11434</code>. For remote Ollama, enter the full host URL (e.g. <code>http://192.168.1.10:11434</code>).
              </p>
            {/if}

            {#if isCloudflareAi}
              <div class="bg-sidebar/50 p-4 rounded-lg border border-accent/20 flex flex-col gap-3">
                <h3 class="font-semibold mb-3 text-sm">Cloudflare Workers AI</h3>
                <div>
                  <label for="cfAccountId" class={labelCls}>Account ID</label>
                  <input
                    id="cfAccountId"
                    type="text"
                    bind:value={cloudflareAccountId}
                    placeholder="abc123def456..."
                    class="{inputCls} font-mono"
                  />
                </div>
                <p class="text-xs text-text-muted mt-2">
                  Find your Account ID in the right sidebar of
                  <a href="https://dash.cloudflare.com" target="_blank" rel="noopener noreferrer" class="text-primary underline"
                    >dash.cloudflare.com</a
                  >
                </p>
              </div>
            {/if}

            {#if isAzure}
              <div class="bg-sidebar/50 p-4 rounded-lg border border-accent/20">
                <h3 class="font-semibold mb-3 text-sm">Azure OpenAI Configuration</h3>
                <div class="flex flex-col gap-3">
                  <div>
                    <label for="azureEndpoint" class={labelCls}>Azure Endpoint</label>
                    <input
                      id="azureEndpoint"
                      type="text"
                      bind:value={azureData.azureEndpoint}
                      placeholder="https://your-resource.openai.azure.com"
                      class="{inputCls} font-mono"
                    />
                  </div>
                  <div>
                    <label for="azureDeployment" class={labelCls}>Deployment Name</label>
                    <input
                      id="azureDeployment"
                      type="text"
                      bind:value={azureData.deployment}
                      placeholder="gpt-4"
                      class="{inputCls} font-mono"
                    />
                  </div>
                  <div>
                    <label for="azureApiVersion" class={labelCls}>API Version</label>
                    <input
                      id="azureApiVersion"
                      type="text"
                      bind:value={azureData.apiVersion}
                      placeholder="2024-10-01-preview"
                      class="{inputCls} font-mono"
                    />
                  </div>
                  <div>
                    <label for="azureOrganization" class={labelCls}>Organization</label>
                    <input
                      id="azureOrganization"
                      type="text"
                      bind:value={azureData.organization}
                      placeholder="Organization ID"
                      class="{inputCls} font-mono"
                    />
                  </div>
                </div>
              </div>
            {/if}

            {#if error}
              <p class="text-xs text-red-500 break-words">{error}</p>
            {/if}

            {#if isCompatible}
              <p class="text-xs text-text-muted">
                Enter the model ID exactly as your compatible endpoint expects it. This model will be saved as the
                connection default.
              </p>
            {/if}

            <div>
              <label for="connPriority" class={labelCls}>Priority</label>
              <input
                id="connPriority"
                type="number"
                min="1"
                bind:value={formPriority}
                class={inputCls}
              />
            </div>

            <div>
              <label for="connProxyPool" class={labelCls}>Proxy Pool</label>
              {#if formProxyMultiGroup}
                <div class="rounded-lg border border-border divide-y divide-border/40 max-h-[180px] overflow-y-auto">
                  {#each availableProxyGroups as grp}
                    <label class="flex items-center gap-2 px-3 py-2 text-sm cursor-pointer hover:bg-surface-2 text-text-main">
                      <input
                        type="checkbox"
                        checked={formProxyGroups.includes(grp.name)}
                        onchange={() => toggleFormProxyGroup(grp.name)}
                        class="h-4 w-4 shrink-0 accent-[var(--color-primary)]"
                      />
                      <span class="flex-1">Group: {grp.name}</span>
                      <span class="text-xs text-text-muted">({grp.active} active)</span>
                    </label>
                  {/each}
                </div>
                <p class="text-xs text-text-muted mt-1.5">
                  {formProxyGroups.length === 0
                    ? 'No group selected — the provider default applies.'
                    : `${formProxyGroups.length} group${formProxyGroups.length === 1 ? '' : 's'} selected — traffic rotates across all of them.`}
                </p>
                <button type="button" onclick={exitProxyMultiGroup} class="text-xs text-primary underline mt-1 cursor-pointer">
                  Use single selection
                </button>
              {:else}
                <div class={selectWrapCls}>
                  <select
                    id="connProxyPool"
                    bind:value={formProxyPoolId}
                    class={selectCls}
                  >
                    <option value="">Provider default</option>
                    <option value={NONE_PROXY_POOL_VALUE}>Direct (no proxy)</option>
                    {#if availableProxyGroups.length > 0}
                      <optgroup label="Proxy Groups">
                        {#each availableProxyGroups as grp}
                          <option value="group:{grp.name}">Group: {grp.name} ({grp.active} active)</option>
                        {/each}
                      </optgroup>
                    {/if}
                    {#if availableProxyTypes.length > 0}
                      <optgroup label="Proxy Types">
                        {#each availableProxyTypes as typ}
                          <option value="type:{typ.type}">Type: {typ.type} ({typ.active} active)</option>
                        {/each}
                      </optgroup>
                    {/if}
                    <optgroup label="Individual Pools">
                      {#each proxyPools as pool (pool.id)}
                        <option value={pool.id}>{pool.name}{pool.group ? ` [${pool.group}]` : ''}{pool.isActive ? '' : ' (inactive)'}</option>
                      {/each}
                    </optgroup>
                  </select>
                  <div class="absolute inset-y-0 right-0 flex items-center pr-3 pointer-events-none text-text-muted">
                    <span class="material-symbols-outlined text-[20px]">expand_more</span>
                  </div>
                </div>
                {#if availableProxyGroups.length > 1 && (formProxyPoolId === '' || formProxyPoolId.startsWith('group:'))}
                  <button type="button" onclick={enterProxyMultiGroup} class="text-xs text-primary underline mt-1.5 cursor-pointer">
                    Select multiple groups
                  </button>
                {/if}
              {/if}
            </div>

            {#if proxyPools.length === 0}
              <p class="text-xs text-text-muted">
                No active proxy pools available. Create one in Proxy Pools page first.
              </p>
            {/if}

            <div class="flex gap-2">
              <Button type="submit" fullWidth disabled={saveDisabled}>
                {saving ? 'Saving...' : 'Save'}
              </Button>
              <Button onclick={onClose} variant="ghost" fullWidth>Cancel</Button>
            </div>
          </form>
        {/if}
      </div>
      </div>
    </div>
  </div>
{/if}
