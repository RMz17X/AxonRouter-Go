<script lang="ts">
  import { onMount, untrack } from 'svelte'
  import { api, getStoredAPIKey, type APIKey, type Settings } from '../../api/client'
  import { emailPrivacy, formatEmailLabel } from '../../lib/privacy'
  import { copyToClipboard } from '../../lib/clipboard'
  import { getModelKind, getModelsByProviderId, PROVIDER_ID_TO_ALIAS } from '../../lib/models'
  import { parseCustomModelsResponse, subscribeCustomModelsChanged } from '../../lib/customModels'
  import type { ProviderCatalogItem } from '../../lib/providers'
  import { type MediaKind, MEDIA_KIND_INFO } from './mediaTypes'
  import { loadMediaRoster, mediaRoster } from './mediaConnectionStore.svelte'

  import TtsExampleCard from './TtsExampleCard.svelte'
  import SttExampleCard from './SttExampleCard.svelte'
  import ProviderConnectionsSection from '../connections/ProviderConnectionsSection.svelte'
  import { normalizeProxyTarget } from '../../lib/proxyBindings'
  import MediaProviderHeader from './MediaProviderHeader.svelte'

  interface Props {
    provider: ProviderCatalogItem
    kind: MediaKind
    apiKeys?: APIKey[]
    settings?: Settings
    providerStats?: Record<string, Record<string, any>>
    onBack: () => void
    onRefresh: () => void
  }

  let {
    provider,
    kind,
    apiKeys = [],
    settings = {},
    providerStats = {},
    onBack,
    onRefresh
  }: Props = $props()

  const KIND_LABELS: Record<string, string> = {
    video: 'Video',
    embedding: 'Embedding',
    tts: 'Text To Speech',
    stt: 'Speech To Text',
    image: 'Text to Image',
    systemone: 'System One',
    webSearch: 'Web Search',
    webFetch: 'Web Fetch'
  }

  const KIND_PATHS: Record<string, string> = {
    video: '/dashboard/media-providers/video',
    embedding: '/dashboard/media-providers/embedding',
    tts: '/dashboard/media-providers/tts',
    stt: '/dashboard/media-providers/stt',
    image: '/dashboard/media-providers/image',
    systemone: '/dashboard/media-providers/systemone',
    webSearch: '/dashboard/media-providers/web',
    webFetch: '/dashboard/media-providers/web'
  }

  let kindTitle = $derived(KIND_LABELS[kind] || MEDIA_KIND_INFO[kind]?.title || kind)

  // Strategy state for the shared Connections section: seeded from
  // settings here (the media page has no loadData of its own), with the
  // same extraction ProviderDetailView's loadData performs.
  let connIsRoundRobin = $state(false)
  let connStickyLimit = $state('1')
  let connLockedProxyGroup = $state('')
  let connLockedProxyPoolId = $state('')

  $effect(() => {
    const strategy = settings?.providerStrategies?.[provider.id]
    connIsRoundRobin = strategy?.fallbackStrategy === 'round-robin'
    connStickyLimit = String(strategy?.stickyRoundRobinLimit ?? 1)
    connLockedProxyGroup =
      (strategy?.proxyPoolId?.startsWith('group:') || strategy?.proxyPoolId?.startsWith('type:') ? strategy.proxyPoolId : '') ||
      (strategy?.proxyGroup ? normalizeProxyTarget(strategy.proxyGroup) : '') ||
      ''
    const rawStrategyPoolId = strategy?.proxyPoolId
    connLockedProxyPoolId =
      rawStrategyPoolId &&
      !rawStrategyPoolId.startsWith('group:') &&
      !rawStrategyPoolId.startsWith('type:') &&
      !rawStrategyPoolId.includes(',') &&
      rawStrategyPoolId !== '__none__' &&
      rawStrategyPoolId !== 'direct'
        ? rawStrategyPoolId
        : ''
  })
  let parentPath = $derived(KIND_PATHS[kind] || `/dashboard/media-providers/${kind}`)

  // The playground's connection picker reads the same per-provider roster the
  // Connections card loads. The global connection list is no longer shipped
  // to the browser, so this cannot be derived from `connections` any more.
  let playgroundConns = $derived(mediaRoster(provider.id).connections)

  $effect(() => {
    const pid = provider.id
    // untrack: loading must not subscribe this effect to the roster entry
    // the loader writes (that loop flooded /api/connections).
    untrack(() => void loadMediaRoster(pid, 1, 25))
  })

  // Models state — upstream parity (ModelsCard kindFilter): builtin filtered by
  // kind + custom models for this provider+kind (providerAlias match, builtin dedupe).
  let customKindModels = $state<Array<{ id: string; name?: string }>>([])
  let rawModels = $derived(getModelsByProviderId(provider.id))
  let mediaModels = $derived.by(() => {
    const builtin = rawModels.filter((m) => getModelKind(m) === kind)
    const seen = new Set(builtin.map((m) => m.id))
    return [...builtin, ...customKindModels.filter((m) => m.id && !seen.has(m.id))]
  })
  let selectedModelId = $state('')

  // Custom media models — upstream SttExampleCard parity: (d.models || [])
  // filtered by kind + providerAlias (alias or id), reload on focus/changed.
  // $effect tracks provider.id/kind so navigation between providers reloads.
  $effect(() => {
    const pid = provider.id
    const k = kind
    const storageAlias = provider.alias || PROVIDER_ID_TO_ALIAS[pid] || pid
    const loadCustom = () => {
      api.getCustomModels?.().then((d: any) => {
        customKindModels = parseCustomModelsResponse(d).filter(
          (m: any) => getModelKind(m) === k && (m.providerAlias === storageAlias || m.providerAlias === pid)
        )
      }).catch(() => {})
    }
    loadCustom()
    const unsub = subscribeCustomModelsChanged(loadCustom)
    return unsub
  })
  let selectedVoice = $state('alloy')
  let ttsResponseFormat = $state('json')
  let sttResponseFormat = $state('json')
  let copiedModelId = $state<string | null>(null)
  let testingModelId = $state<string | null>(null)
  let modelTestResults = $state<Record<string, { ok: boolean; error?: string; note?: string; latency?: number }>>({})

  $effect(() => {
    if (mediaModels.length > 0 && !selectedModelId) {
      selectedModelId = mediaModels[0].id
    }
  })

  function resolveQualifiedModel(rawModelId: string): string {
    const p = provider.alias || provider.id
    if (!rawModelId) return p
    if (rawModelId.startsWith(`${provider.id}/`) || (provider.alias && rawModelId.startsWith(`${provider.alias}/`))) {
      return rawModelId
    }
    return `${p}/${rawModelId}`
  }

  function handleCopyModel(id: string) {
    const full = resolveQualifiedModel(id)
    copyToClipboard(full)
    copiedModelId = id
    setTimeout(() => { copiedModelId = null }, 2000)
  }

  async function handleTestModel(modelId: string) {
    const full = resolveQualifiedModel(modelId)
    testingModelId = modelId
    const start = performance.now()
    try {
      // The kind picks the endpoint the probe travels on, exactly like the Run
      // button below it — probing a System One model through chat completions
      // is what made this button fail while the button beside it worked.
      const res = await api.testModel(full, kind)
      modelTestResults[modelId] = {
        ok: res.ok,
        error: res.error,
        note: res.note,
        latency: res.latencyMs ?? Math.round(performance.now() - start),
      }
    } catch (err) {
      modelTestResults[modelId] = { ok: false, error: err instanceof Error ? err.message : 'Error', latency: Math.round(performance.now() - start) }
    } finally {
      testingModelId = null
    }
  }

  // Config attributes
  const FIELD_SCHEMA: Record<string, { label: string; format: (v: any) => string; isLink?: boolean; mono?: boolean }> = {
    mode: { label: 'Mode', format: (v) => v },
    defaultModel: { label: 'Model', format: (v) => v, mono: true },
    baseUrl: { label: 'Endpoint', format: (v) => v, isLink: true, mono: true },
    costPerQuery: { label: 'Cost / call', format: (v) => v === 0 ? 'Free' : `$${Number(v).toFixed(4)}` },
    pricingUrl: { label: 'Pricing', format: () => 'View pricing', isLink: true },
    freeTier: { label: 'Free tier', format: (v) => v },
    freeMonthlyQuota: { label: 'Free quota', format: (v) => v === 0 ? '—' : v >= 999999 ? 'Unlimited' : `${Number(v).toLocaleString()} / mo` },
    searchTypes: { label: 'Types', format: (v) => Array.isArray(v) ? v.join(', ') : String(v) },
    formats: { label: 'Formats', format: (v) => Array.isArray(v) ? v.join(', ') : String(v) },
    maxMaxResults: { label: 'Max results', format: (v) => String(v) },
    maxCharacters: { label: 'Max chars', format: (v) => Number(v).toLocaleString() },
  }

  let effectiveConfig = $derived.by(() => {
    if (kind === 'webFetch') {
      return (provider as any).fetchConfig || null
    }
    if (kind === 'tts') {
      return (provider as any).ttsConfig || null
    }
    if (kind === 'stt') {
      return (provider as any).sttConfig || null
    }
    if (kind === 'embedding') {
      return (provider as any).embeddingConfig || null
    }
    if (kind === 'systemone') {
      return (provider as any).systemoneConfig || null
    }
    if (kind === 'webSearch') {
      if ((provider as any).searchConfig) {
        return (provider as any).searchConfig
      }
      if ((provider as any).searchViaChat) {
        const svc = (provider as any).searchViaChat
        return {
          mode: 'chat-completions',
          defaultModel: svc.defaultModel,
          pricingUrl: svc.pricingUrl,
          freeTier: svc.freeTier,
        }
      }
      return { mode: 'chat-completions', defaultModel: mediaModels[0]?.id || provider.alias || provider.id }
    }
    if (kind === 'video' || kind === 'image') {
      return { mode: 'chat-completions', defaultModel: mediaModels[0]?.id || provider.alias || provider.id }
    }
    return null
  })

  let configRows = $derived.by(() => {
    if (!effectiveConfig) return []
    return Object.entries(FIELD_SCHEMA)
      .filter(([key]) => effectiveConfig[key] !== undefined && effectiveConfig[key] !== null && effectiveConfig[key] !== '')
      .map(([key, schema]) => ({
        key,
        label: schema.label,
        value: schema.format(effectiveConfig[key]),
        isLink: schema.isLink,
        mono: schema.mono,
        raw: effectiveConfig[key],
      }))
  })

  // Example inputs & runner
  let activeApiKey = $state('')
  let selectedConnId = $state('')
  let exampleInput = $state('')
  let exampleQuestion = $state('Does this request require urgent attention?')
  let searchType = $state('web')
  let maxResults = $state(5)
  let country = $state('')
  let language = $state('')
  let fetchFormat = $state('markdown')
  let fetchMaxChars = $state(0)
  let copiedCurl = $state(false)
  let isTestingExample = $state(false)
  let exampleResponse = $state<string | null>(null)
  let exampleLatency = $state<number | null>(null)
  let videoConnectionId = $state('')
  let pollStates = $state<Record<string, { loading: boolean; status: string; url: string; error: string }>>({})


  type MediaPreview = { kind: 'image' | 'video'; url: string }

  // Provider responses point at CDN objects with wildly different key names.
  // Only media-looking URLs are rendered, so host links and next-step strings
  // never turn into broken previews.
  function collectMediaPreviews(value: unknown): MediaPreview[] {
    const out: MediaPreview[] = []
    const seen = new Set<string>()
    const add = (preview: MediaPreview) => {
      if (seen.has(preview.url)) return
      if (out.length >= 8) return
      seen.add(preview.url)
      out.push(preview)
    }
    const walk = (node: unknown) => {
      if (node === null || typeof node !== 'object') return
      if (Array.isArray(node)) {
        for (const item of node) walk(item)
        return
      }
      for (const [childKey, child] of Object.entries(node)) {
        if (typeof child === 'string') {
          const lower = childKey.toLowerCase()
          if (/^data:image\/[a-z0-9+.-]+;base64,/i.test(child) && lower === 'b64_json') {
            add({ kind: 'image', url: child })
            continue
          }
          if (/^https?:\/\//i.test(child)) {
            const imageExt = /\.(png|jpe?g|gif|webp|bmp|avif)(\?|$)/i.test(child)
            const videoExt = /\.(mp4|webm|mov|m4v|avi)(\?|$)/i.test(child)
            const blocked = ['callback', 'webhook', 'api', 'docs', 'base', 'token', 'auth', 'next']
            const genericUrl = lower.endsWith('url') && !blocked.some((part) => lower.includes(part))
            const isVideo = videoExt || lower.includes('video') || lower.includes('movie')
            const isImage = imageExt || lower.includes('image') || lower.includes('photo') || genericUrl
            if (isVideo) add({ kind: 'video', url: child })
            else if (isImage) add({ kind: 'image', url: child })
          }
          continue
        }
        walk(child)
      }
    }
    walk(value)
    return out
  }
  type VideoTask = {
    taskId: string
    status: string
    model: string
    duration: number | null
    resolution: string
    nextStep: string
    key: string
  }

  function firstString(source: Record<string, any>, keys: string[]): string {
    for (const key of keys) {
      const value = source[key]
      if (typeof value === 'string' && value.trim()) return value
    }
    return ''
  }

  function extractVideoTask(value: unknown): VideoTask | null {
    const root = value && typeof value === 'object' ? (value as Record<string, any>) : null
    if (!root) return null
    const nested = root.task && typeof root.task === 'object' ? (root.task as Record<string, any>) : null
    const merged = nested ? { ...root, ...nested } : root
    const taskId = firstString(merged, ['task_id', 'request_id'])
    if (!taskId) return null
    const rawDuration = merged.duration
    const duration = typeof rawDuration === 'number'
      ? rawDuration
      : typeof rawDuration === 'string' && rawDuration.trim() && Number.isFinite(Number(rawDuration))
        ? Number(rawDuration)
        : null
    return {
      taskId,
      status: firstString(merged, ['status', 'state']),
      model: firstString(merged, ['model']),
      duration,
      resolution: firstString(merged, ['resolution']),
      nextStep: firstString(merged, ['next_step']),
      key: taskId,
    }
  }

  let videoTasks = $derived.by<VideoTask[]>(() => {
    if (!exampleResponse || !/^[[{]/.test(exampleResponse.trim())) return []
    try {
      const task = extractVideoTask(JSON.parse(exampleResponse))
      return task ? [task] : []
    } catch {
      return []
    }
  })

  async function pollVideoTask(task: VideoTask) {
    pollStates = {
      ...pollStates,
      [task.taskId]: { loading: true, status: task.status, url: '', error: '' },
    }
    try {
      const headers: Record<string, string> = {}
      if (activeApiKey) headers['Authorization'] = `Bearer ${activeApiKey}`
      const connection = videoConnectionId || selectedConnId
      if (connection) headers['x-connection-id'] = connection
      const res = await fetch(`/v1/videos/${encodeURIComponent(task.taskId)}`, { headers })
      const text = await res.text()
      let json: any = null
      try {
        json = JSON.parse(text)
      } catch {
        json = null
      }
      const pollUrl = json?.video_url || json?.content?.url || json?.task?.video_url || json?.task?.content?.url || ''
      const status = json?.status || json?.task?.status || String(res.status)
      pollStates = {
        ...pollStates,
        [task.taskId]: {
          loading: false,
          status,
          url: typeof pollUrl === 'string' ? pollUrl : '',
          error: res.ok ? '' : text || `HTTP ${res.status}`,
        },
      }
    } catch (err) {
      pollStates = {
        ...pollStates,
        [task.taskId]: {
          loading: false,
          status: task.status,
          url: '',
          error: err instanceof Error ? err.message : String(err),
        },
      }
    }
  }


  let mediaPreviews = $derived.by<MediaPreview[]>(() => {
    if (!exampleResponse || !/^[[{]/.test(exampleResponse.trim())) return []
    try {
      return collectMediaPreviews(JSON.parse(exampleResponse))
    } catch {
      return []
    }
  })

  $effect(() => {
    if (kind === 'video') {
      exampleInput = 'A serene lake at sunset'
    } else if (kind === 'image') {
      exampleInput = 'A cute cat wearing a hat'
    } else if (kind === 'tts') {
      exampleInput = 'Hello, this is a text to speech test.'
    } else if (kind === 'stt') {
      exampleInput = 'audio.mp3'
    } else if (kind === 'embedding') {
      exampleInput = 'The quick brown fox jumps over the lazy dog'
    } else if (kind === 'systemone') {
      exampleInput = 'My payments have failed for three days and I am losing sales. Please help now.'
    } else if (kind === 'webSearch') {
      exampleInput = 'What is the latest news about AI?'
    } else {
      exampleInput = 'https://example.com'
    }
  })

  $effect(() => {
    if (apiKeys && apiKeys.length > 0) {
      const active = apiKeys.find((k) => k.isActive === 1 && k.key)
      if (active?.key) activeApiKey = active.key
    }
  })

  onMount(() => {
    const stored = getStoredAPIKey()
    if (stored) activeApiKey = stored
  })

  let exampleEndpoint = $derived.by(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://localhost:3177'
    if (kind === 'video') return `${origin}/v1/videos/generations`
    if (kind === 'image') return `${origin}/v1/images/generations`
    if (kind === 'tts') return `${origin}/v1/audio/speech`
    if (kind === 'stt') return `${origin}/v1/audio/transcriptions`
    if (kind === 'embedding') return `${origin}/v1/embeddings`
    if (kind === 'systemone') return `${origin}/v1/systemone`
    if (kind === 'webSearch') return `${origin}/v1/search`
    return `${origin}/v1/web/fetch`
  })

  let videoExampleBody = $derived.by(() => {
    const model = selectedModelId || mediaModels[0]?.id || ''
    return {
      model: resolveQualifiedModel(model),
      prompt: exampleInput || 'A serene lake at sunset',
      duration: model === 'MiniMax-H3-Max' ? 5 : 6,
      resolution: model === 'MiniMax-H3' ? '2K' : '768P',
      ratio: '16:9'
    }
  })
  let videoExamplePayload = $derived(JSON.stringify(videoExampleBody))

  let exampleCurl = $derived.by(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://localhost:3177'
    const key = activeApiKey || 'YOUR_KEY'
    const defaultModel = selectedModelId || mediaModels[0]?.id || ''
    const qualifiedModel = resolveQualifiedModel(defaultModel)


    if (kind === 'video') {
      return `curl -X POST ${origin}/v1/videos/generations \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '${videoExamplePayload}'`
    }
    if (kind === 'image') {
      return `curl -X POST ${origin}/v1/images/generations \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}","prompt":"${exampleInput || 'A cute cat wearing a hat'}","n":1,"size":"auto","quality":"auto","background":"auto","image_detail":"high","output_format":"png"}'`
    }
    if (kind === 'embedding') {
      return `curl -X POST ${origin}/v1/embeddings \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}","input":"${exampleInput || 'The quick brown fox jumps over the lazy dog'}"}'`
    }
    if (kind === 'tts') {
      return `curl -X POST ${origin}/v1/audio/speech \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}/${selectedVoice || 'alloy'}","input":"${exampleInput || 'Hello, this is a text to speech test.'}"}' \\\n  --output speech.mp3`
    }
    if (kind === 'stt') {
      return `curl -X POST ${origin}/v1/audio/transcriptions \\\n  -H "Authorization: Bearer ${key}" \\\n  -F "file=@${exampleInput || 'audio.mp3'}" \\\n  -F "model=${qualifiedModel}" \\\n  -F "response_format=${sttResponseFormat}"`
    }
    if (kind === 'systemone') {
      return `curl -X POST ${origin}/v1/systemone \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}","state":"${exampleInput}","questions":{"is_urgent":{"type":"noul","instructions":"${exampleQuestion}"}}}'`
    }
    if (kind === 'webSearch') {
      const extra: Record<string, any> = {
        search_type: searchType,
        max_results: maxResults,
      }
      if (country.trim()) extra.country = country.trim()
      if (language.trim()) extra.language = language.trim()
      const reqObj = {
        model: provider.alias || provider.id,
        query: exampleInput,
        ...extra,
      }
      return `curl -X POST ${origin}/v1/search \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '${JSON.stringify(reqObj)}'`
    }
    if (kind === 'webFetch') {
      const reqObj: Record<string, any> = {
        model: provider.alias || provider.id,
        url: exampleInput,
        format: fetchFormat,
      }
      if (fetchMaxChars > 0) reqObj.max_characters = fetchMaxChars
      return `curl -X POST ${origin}/v1/web/fetch \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '${JSON.stringify(reqObj)}'`
    }
    return ''
  })

  let defaultResponse = $derived.by(() => {
    if (kind === 'video') return `{\n  "data": [\n    { "url": "https://..." }\n  ]\n}`
    if (kind === 'image') return `{\n  "data": [\n    { "url": "https://...", "b64_json": "..." }\n  ]\n}`
    if (kind === 'tts') return `// Audio generated (binary MP3)\n// Or response_format=json:\n{\n  "format": "mp3",\n  "audio": "//NExAANa..."\n}`
    if (kind === 'stt') return `{\n  "text": "Hello world..."\n}`
    if (kind === 'embedding') return `{\n  "object": "list",\n  "data": [{\n    "object": "embedding",\n    "index": 0,\n    "embedding": [0.002301, -0.019212, 0.004815, ...]\n  }],\n  "model": "${selectedModelId || 'default'}",\n  "usage": { "prompt_tokens": 9, "total_tokens": 9 }\n}`
    if (kind === 'systemone') return `{\n  "model": "${selectedModelId || 'jev-1.13'}",\n  "answers": {\n    "is_urgent": { "type": "noul", "noul": 0.99 }\n  },\n  "usage": { "input_tokens": 312, "output_tokens": 48 }\n}`
    if (kind === 'webSearch') return `{\n  "results": [\n    { "title": "Example Domain", "url": "https://example.com", "snippet": "Hello world..." }\n  ]\n}`
    return `{\n  "title": "Example Domain",\n  "text": "Hello world..."\n}`
  })

  function copyCurl() {
    copyToClipboard(exampleCurl)
    copiedCurl = true
    setTimeout(() => { copiedCurl = false }, 2000)
  }

  async function handleTestExample() {
    isTestingExample = true
    exampleResponse = null
    pollStates = {}
    const start = performance.now()
    try {
      const defaultModel = selectedModelId || mediaModels[0]?.id || ''
      const qualifiedModel = resolveQualifiedModel(defaultModel)

      const headers: Record<string, string> = {}
      if (activeApiKey) headers['Authorization'] = `Bearer ${activeApiKey}`
      if (selectedConnId) {
        headers['x-connection-id'] = selectedConnId
        headers['x-provider-connection-id'] = selectedConnId
      }
      if (kind === 'video' && videoConnectionId) {
        headers['x-connection-id'] = videoConnectionId
        headers['x-provider-connection-id'] = videoConnectionId
      }

      let res: Response
      if (kind === 'video') {
        headers['Content-Type'] = 'application/json'
        res = await fetch('/v1/videos/generations', {
          method: 'POST',
          headers,
          body: videoExamplePayload
        })
      } else if (kind === 'image') {
        headers['Content-Type'] = 'application/json'
        res = await fetch('/v1/images/generations', {
          method: 'POST',
          headers,
          body: JSON.stringify({ model: qualifiedModel, prompt: exampleInput, n: 1, size: 'auto', quality: 'auto', background: 'auto', image_detail: 'high', output_format: 'png' })
        })
      } else if (kind === 'tts') {
        headers['Content-Type'] = 'application/json'
        res = await fetch(`/v1/audio/speech?response_format=${ttsResponseFormat || 'json'}`, {
          method: 'POST',
          headers,
          body: JSON.stringify({
            model: `${qualifiedModel}/${selectedVoice || 'alloy'}`,
            input: exampleInput,
            voice: selectedVoice || 'alloy',
            response_format: ttsResponseFormat || 'json'
          })
        })
      } else if (kind === 'stt') {
        const formData = new FormData()
        formData.append('model', qualifiedModel)
        formData.append('response_format', sttResponseFormat || 'json')
        const dummyBlob = new Blob(['ID3...'], { type: 'audio/mp3' })
        formData.append('file', dummyBlob, exampleInput || 'audio.mp3')
        res = await fetch('/v1/audio/transcriptions', {
          method: 'POST',
          headers,
          body: formData
        })
      } else if (kind === 'embedding') {
        headers['Content-Type'] = 'application/json'
        res = await fetch('/v1/embeddings', {
          method: 'POST',
          headers,
          body: JSON.stringify({ model: qualifiedModel, input: exampleInput })
        })
      } else if (kind === 'systemone') {
        headers['Content-Type'] = 'application/json'
        res = await fetch('/v1/systemone', {
          method: 'POST',
          headers,
          body: JSON.stringify({ model: qualifiedModel, state: exampleInput, questions: { is_urgent: { type: 'noul', instructions: exampleQuestion } } })
        })
      } else if (kind === 'webSearch') {
        headers['Content-Type'] = 'application/json'
        const extra: Record<string, any> = {
          search_type: searchType,
          max_results: maxResults,
        }
        if (country.trim()) extra.country = country.trim()
        if (language.trim()) extra.language = language.trim()
        res = await fetch('/v1/search', {
          method: 'POST',
          headers,
          body: JSON.stringify({
            model: provider.alias || provider.id,
            query: exampleInput,
            ...extra,
          }),
        })
      } else if (kind === 'webFetch') {
        headers['Content-Type'] = 'application/json'
        const reqObj: Record<string, any> = {
          model: provider.alias || provider.id,
          url: exampleInput,
          format: fetchFormat,
        }
        if (fetchMaxChars > 0) reqObj.max_characters = fetchMaxChars
        res = await fetch('/v1/web/fetch', {
          method: 'POST',
          headers,
          body: JSON.stringify(reqObj),
        })
      } else {
        throw new Error(`No example endpoint for kind: ${kind}`)
      }

      exampleLatency = Math.round(performance.now() - start)
      const cType = res.headers.get('content-type') || ''
      if (cType.includes('application/json')) {
        const json = await res.json()
        exampleResponse = JSON.stringify(json, null, 2)
      } else if (cType.includes('audio/') || cType.includes('octet-stream')) {
        const blob = await res.blob()
        exampleResponse = `// Received audio binary: ${blob.type || 'audio/mp3'} (${blob.size} bytes)`
      } else {
        const txt = await res.text()
        exampleResponse = txt || `Status: ${res.status} ${res.statusText}`
      }
    } catch (err) {
      exampleResponse = `Error: ${err instanceof Error ? err.message : String(err)}`
      exampleLatency = Math.round(performance.now() - start)
    } finally {
      isTestingExample = false
    }
  }

</script>

<div class="flex flex-col gap-8 animate-fade-in max-w-7xl mx-auto">
  <!-- 1-2. Header + Notice Banner. Extracted to its own component: the
       email-masking toggle lives with the header that owns it. -->
  <MediaProviderHeader {provider} {kind} {kindTitle} {parentPath} onBack={onBack} />

  <!-- 3. Connections Card: the shared ProviderConnectionsSection, the
       same component the provider detail page renders — one roster UI
       (toolbar, proxy lock, probing, modals) for both pages. -->
  {#if !provider.noAuth}
    <ProviderConnectionsSection
      providerId={provider.id}
      {provider}
      {providerStats}
      {settings}
      bind:isRoundRobin={connIsRoundRobin}
      bind:stickyLimit={connStickyLimit}
      bind:lockedProxyGroup={connLockedProxyGroup}
      bind:lockedProxyPoolId={connLockedProxyPoolId}
      {onRefresh}
    />
  {/if}

  <!-- 4. Models Card (for kinds that have models) -->
  {#if kind !== 'tts' && kind !== 'webSearch' && kind !== 'webFetch'}
    <div class="bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-soft)] p-6">
      <div class="flex items-center justify-between mb-4">
        <h2 class="text-lg font-semibold text-text-main">Models — {kind.toUpperCase()}</h2>
      </div>
      {#if mediaModels.length === 0}
        <p class="text-xs text-text-muted italic">No models registered for this kind.</p>
      {:else}
        <div class="flex flex-wrap gap-3">
          {#each mediaModels as m (m.id)}
            {@const verdict = modelTestResults[m.id]}
            <div
              class="group px-3 py-2 rounded-lg border flex items-center gap-2 hover:bg-sidebar/50
                {verdict?.ok ? 'border-green-500/40' : verdict ? 'border-red-500/40' : 'border-border'}"
            >
              <span
                class="material-symbols-outlined text-base text-text-muted"
                style="color: {verdict?.ok ? '#22c55e' : verdict ? '#ef4444' : 'inherit'}"
              >
                {verdict?.ok ? 'check_circle' : verdict ? 'cancel' : 'smart_toy'}
              </span>
              <div class="flex flex-col gap-1 min-w-0">
                <code class="text-xs text-text-muted font-mono bg-sidebar px-1.5 py-0.5 rounded">{m.id}</code>
                <span class="text-[9px] text-text-muted/70 italic pl-1">{m.name || m.id}</span>
                {#if verdict}
                  <span
                    class="text-[9px] pl-1 max-w-[220px] truncate {verdict.ok ? 'text-green-600 dark:text-green-400' : 'text-red-500'}"
                    title={verdict.error || verdict.note || ''}
                  >
                    {verdict.ok
                      ? `${verdict.latency ?? 0} ms${verdict.note ? ` · ${verdict.note}` : ''}`
                      : verdict.error || 'Test failed'}
                  </span>
                {/if}
              </div>
              <div class="flex items-center gap-1 ml-2">
                <button
                  type="button"
                  onclick={() => handleTestModel(m.id)}
                  disabled={testingModelId === m.id}
                  class="p-1 hover:bg-surface-2 rounded text-text-muted hover:text-primary transition-colors cursor-pointer disabled:cursor-not-allowed"
                  title={verdict?.error || (verdict?.ok ? `Test passed in ${verdict.latency ?? 0} ms` : 'Test Model')}
                >
                  <span class="material-symbols-outlined text-sm {testingModelId === m.id ? 'animate-spin' : ''}">science</span>
                </button>
                <button
                  type="button"
                  onclick={() => handleCopyModel(m.id)}
                  class="p-1 hover:bg-surface-2 rounded text-text-muted hover:text-primary transition-colors cursor-pointer"
                  title="Copy Model ID"
                >
                  <span class="material-symbols-outlined text-sm">{copiedModelId === m.id ? 'check' : 'content_copy'}</span>
                </button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </div>
  {/if}

  <!-- 5. Config Card -->
  {#if configRows.length > 0 || provider.notice?.text}
    <div class="bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-soft)] p-6">
      <div class="flex items-center justify-between mb-3">
        <h2 class="text-lg font-semibold text-text-main">{kindTitle} Config</h2>
        {#if provider.notice?.apiKeyUrl || provider.website}
          <a
            href={provider.notice?.apiKeyUrl || provider.website}
            target="_blank"
            rel="noopener noreferrer"
            class="text-xs text-primary hover:underline inline-flex items-center gap-1"
          >
            <span class="material-symbols-outlined text-sm">open_in_new</span>
            Get API Key
          </a>
        {/if}
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-6 gap-y-2">
        {#each configRows as r (r.key)}
          <div class="flex items-center gap-3 min-w-0">
            <span class="text-xs text-text-muted w-28 shrink-0">{r.label}</span>
            {#if r.isLink}
              <a
                href={r.raw}
                target="_blank"
                rel="noopener noreferrer"
                class="text-sm text-primary hover:underline truncate {r.mono ? 'font-mono' : ''}"
              >
                {r.value}
              </a>
            {:else}
              <span class="text-sm text-text-main truncate {r.mono ? 'font-mono' : ''}">
                {r.value}
              </span>
            {/if}
          </div>
        {/each}
        {#if provider.notice?.text}
          <div class="flex items-start gap-3 min-w-0 sm:col-span-2">
            <span class="text-xs text-text-muted w-28 shrink-0 mt-0.5">Notice</span>
            <span class="text-sm text-text-main leading-relaxed">{provider.notice.text}</span>
          </div>
        {/if}
      </div>
    </div>
  {/if}

  <!-- 6. Example Playground Card -->
  {#if kind === 'tts'}
    <TtsExampleCard providerId={provider.id} {apiKeys} />
  {:else if kind === 'stt'}
    <SttExampleCard providerId={provider.id} {apiKeys} />
  {:else}
    <div class="bg-surface border border-border-subtle rounded-brand-lg shadow-[var(--shadow-soft)] p-6">
    <h2 class="text-lg font-semibold text-text-main mb-4">Example</h2>
    <div class="flex flex-col gap-2.5">
      <!-- Model selector (if media models exist) -->
      {#if mediaModels.length > 0}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Model</span>
          <div class="w-full min-w-0 flex-1">
            <select
              bind:value={selectedModelId}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main"
            >
              {#each mediaModels as m}
                <option value={m.id}>{m.name || m.id}</option>
              {/each}
            </select>
          </div>
        </div>
      {/if}

      <!-- Endpoint -->
      <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
        <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Endpoint</span>
        <div class="w-full min-w-0 flex-1">
          <span class="px-3 py-1.5 text-sm font-mono text-text-main bg-sidebar rounded-lg truncate block">
            {exampleEndpoint}
          </span>
        </div>
      </div>

      <!-- API Key -->
      <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
        <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">API Key</span>
        <div class="w-full min-w-0 flex-1">
          <span class="px-3 py-1.5 text-sm font-mono text-text-main bg-sidebar rounded-lg truncate block">
            {#if activeApiKey}
              {activeApiKey.slice(0, 8) + '•'.repeat(Math.min(20, Math.max(0, activeApiKey.length - 8)))}
            {:else}
              <span class="text-text-muted italic">No key configured</span>
            {/if}
          </span>
        </div>
      </div>

      <!-- Connection selector -->
      <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
        <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Connection</span>
        <div class="w-full min-w-0 flex-1">
          <select
            bind:value={selectedConnId}
            class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main"
          >
            <option value="">Auto (by priority)</option>
            {#each playgroundConns as conn}
              <option value={conn.id}>{formatEmailLabel(conn.displayName || conn.name || conn.email || conn.id.slice(0, 8), $emailPrivacy)}</option>
            {/each}
          </select>
        </div>
      </div>

      {#if kind === 'video'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Video Conn</span>
          <div class="w-full min-w-0 flex-1">
            <input
              bind:value={videoConnectionId}
              placeholder="Optional · override for create + poll"
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
      {/if}

      <!-- Kind-specific inputs -->
      {#if kind === 'video' || kind === 'image'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Prompt</span>
          <div class="w-full min-w-0 flex-1 relative">
            <input
              bind:value={exampleInput}
              class="w-full px-3 py-1.5 pr-7 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
            {#if exampleInput}
              <button
                type="button"
                onclick={() => (exampleInput = '')}
                class="absolute right-2 top-1/2 -translate-y-1/2 text-text-muted hover:text-primary transition-colors cursor-pointer"
              >
                <span class="material-symbols-outlined text-[14px]">close</span>
              </button>
            {/if}
          </div>
        </div>
      {:else if kind === 'embedding'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Input</span>
          <div class="w-full min-w-0 flex-1 relative">
            <input
              bind:value={exampleInput}
              class="w-full px-3 py-1.5 pr-7 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
            {#if exampleInput}
              <button
                type="button"
                onclick={() => (exampleInput = '')}
                class="absolute right-2 top-1/2 -translate-y-1/2 text-text-muted hover:text-primary transition-colors cursor-pointer"
              >
                <span class="material-symbols-outlined text-[14px]">close</span>
              </button>
            {/if}
          </div>
        </div>
      {:else if kind === 'systemone'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">State</span>
          <div class="w-full min-w-0 flex-1">
            <input
              bind:value={exampleInput}
              placeholder="Situation, support ticket, or text to evaluate"
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Question</span>
          <div class="w-full min-w-0 flex-1">
            <input
              bind:value={exampleQuestion}
              placeholder="Enter evaluation question or criteria"
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
      {:else if kind === 'webSearch'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Query</span>
          <div class="w-full min-w-0 flex-1 relative">
            <input
              bind:value={exampleInput}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Type</span>
          <div class="w-full min-w-0 flex-1">
            <select
              bind:value={searchType}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main"
            >
              <option value="web">web</option>
              <option value="news">news</option>
            </select>
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Max results</span>
          <div class="w-full min-w-0 flex-1">
            <input
              type="number"
              min="1"
              max="100"
              bind:value={maxResults}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Country</span>
          <div class="w-full min-w-0 flex-1">
            <input
              type="text"
              bind:value={country}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Language</span>
          <div class="w-full min-w-0 flex-1">
            <input
              type="text"
              bind:value={language}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
      {:else if kind === 'webFetch'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">URL</span>
          <div class="w-full min-w-0 flex-1">
            <input
              bind:value={exampleInput}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Format</span>
          <div class="w-full min-w-0 flex-1">
            <select
              bind:value={fetchFormat}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main"
            >
              <option value="markdown">markdown</option>
              <option value="text">text</option>
              <option value="html">html</option>
            </select>
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Max chars</span>
          <div class="w-full min-w-0 flex-1">
            <input
              type="number"
              min="0"
              bind:value={fetchMaxChars}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
      {/if}

      <!-- REQUEST Section -->
      <div class="mt-2">
        <div class="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between mb-1.5">
          <span class="text-xs font-semibold text-text-muted uppercase tracking-wider">Request</span>
          <div class="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center">
            <button
              type="button"
              onclick={copyCurl}
              class="inline-flex items-center gap-1 text-xs text-text-muted hover:text-primary transition-colors cursor-pointer mr-2"
            >
              <span class="material-symbols-outlined text-[14px]">content_copy</span>
              {copiedCurl ? 'Copied' : 'Copy'}
            </button>
            <button
              type="button"
              onclick={handleTestExample}
              disabled={isTestingExample}
              class="flex w-full sm:w-auto items-center justify-center gap-1.5 px-3 py-1 rounded-lg bg-primary text-white text-xs font-medium hover:bg-primary/90 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
            >
              <span class="material-symbols-outlined text-[14px]">play_arrow</span>
              {isTestingExample ? 'Running...' : 'Run'}
            </button>
          </div>
        </div>
        <pre class="bg-sidebar rounded-lg px-3 py-2.5 text-xs font-mono text-text-main overflow-x-auto whitespace-pre-wrap break-all">{exampleCurl}</pre>
      </div>

      <!-- RESPONSE Section -->
      <div>
        <div class="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between mb-1.5">
          <span class="text-xs font-semibold text-text-muted uppercase tracking-wider">
            Response {exampleLatency ? `(${exampleLatency}ms)` : ''}
          </span>
        </div>
        <pre class="bg-sidebar rounded-lg px-3 py-2.5 text-xs font-mono text-text-main overflow-x-auto whitespace-pre-wrap break-all opacity-70">{exampleResponse || defaultResponse}</pre>

      {#if kind === 'video' && videoTasks.length > 0}
        <div class="mt-3 grid gap-3 sm:grid-cols-2">
          {#each videoTasks as task (task.key)}
            {@const poll = pollStates[task.taskId]}
            <div class="rounded-brand border border-border-subtle bg-bg-alt p-3 flex flex-col gap-2">
              <div class="flex items-center gap-2 min-w-0">
                <span class="material-symbols-outlined text-base text-primary shrink-0 {poll?.loading ? 'animate-spin' : ''}">
                  {poll?.loading ? 'progress_activity' : 'movie'}
                </span>
                <div class="min-w-0 flex-1">
                  <code class="block text-[11px] text-text-main font-mono truncate" title={task.taskId}>{task.taskId}</code>
                  <span class="text-[10px] text-text-muted uppercase tracking-wider">{poll?.status || task.status || 'queued'}</span>
                </div>
                <button
                  type="button"
                  onclick={() => pollVideoTask(task)}
                  disabled={poll?.loading}
                  class="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg bg-primary text-white text-[11px] font-medium hover:bg-primary/90 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
                >
                  <span class="material-symbols-outlined text-[14px] {poll?.loading ? 'animate-spin' : ''}">
                    {poll?.loading ? 'progress_activity' : 'refresh'}
                  </span>
                  {poll?.loading ? 'Polling...' : 'Poll'}
                </button>
              </div>

              <dl class="grid grid-cols-2 gap-x-3 gap-y-1 text-[10px]">
                {#if task.model}
                  <div class="min-w-0"><dt class="text-text-muted">Model</dt><dd class="text-text-main truncate">{task.model}</dd></div>
                {/if}
                {#if task.duration !== null}
                  <div><dt class="text-text-muted">Duration</dt><dd class="text-text-main">{task.duration}s</dd></div>
                {/if}
                {#if task.resolution}
                  <div><dt class="text-text-muted">Resolution</dt><dd class="text-text-main">{task.resolution}</dd></div>
                {/if}
                {#if task.nextStep}
                  <div><dt class="text-text-muted">Next</dt><dd class="text-text-main">{task.nextStep}</dd></div>
                {/if}
                {#if poll?.url}
                  <div class="col-span-2 min-w-0">
                    <dt class="text-text-muted">URL</dt>
                    <dd class="text-primary"><a href={poll.url} target="_blank" rel="noopener noreferrer" class="underline break-all">{poll.url}</a></dd>
                  </div>
                {/if}
              </dl>
              {#if poll?.error}
                <p class="text-[10px] text-red-500 break-all">{poll.error}</p>
              {/if}
            </div>
          {/each}
        </div>
      {/if}

      {#if mediaPreviews.length > 0}
        <div class="mt-3 grid gap-3 sm:grid-cols-2">
          {#each mediaPreviews as preview, i (preview.url + i)}
            {#if preview.kind === 'image'}
              <img
                src={preview.url}
                alt="Generated preview"
                loading="lazy"
                class="w-full max-h-80 rounded-brand border border-border-subtle bg-bg-alt object-contain"
              />
            {:else}
              <video
                src={preview.url}
                controls
                playsinline
                preload="metadata"
                aria-label="Generated video result"
                class="w-full max-h-80 rounded-brand border border-border-subtle bg-bg-alt"
              ><track kind="captions" /></video>
            {/if}
          {/each}
        </div>
      {/if}
      </div>
    </div>
    </div>
  {/if}
</div>
