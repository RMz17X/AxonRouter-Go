<script lang="ts">
  import { onMount, tick } from 'svelte'
  import { api } from '../api/client'

  let {
    onSuccess,
  }: {
    onSuccess?: () => void
  } = $props()

  let password = $state('')
  let newPassword = $state('')
  let showPassword = $state(false)
  let isLoading = $state(false)
  let errorMessage = $state('')
  let resetHint = $state('')
  let retryAfter = $state(0)
  let hasPassword = $state<boolean | null>(null)
  let authMode = $state('password')
  let samlConfigured = $state(false)
  let samlLoginLabel = $state('Sign in with SAML SSO')
  let mustChange = $state(false)

  // Countdown for rate-limit lockout (upstream retryAfter).
  $effect(() => {
    if (retryAfter <= 0) return
    const id = setInterval(() => {
      retryAfter = retryAfter > 0 ? retryAfter - 1 : 0
    }, 1000)
    return () => clearInterval(id)
  })

  onMount(() => {
    // Surface SSO callback failures (?error=...) like upstream /login.
    const queryError = new URLSearchParams(window.location.search).get('error')
    if (queryError) errorMessage = queryError
    const controller = new AbortController()
    const timeoutId = setTimeout(() => controller.abort(), 5000)
    fetch('/api/auth/status', { signal: controller.signal })
      .then(async (res) => {
        clearTimeout(timeoutId)

        if (!res.ok) {
          // Safe fallback to avoid an infinite loading state.
          hasPassword = true
          tick().then(focusPasswordField)
          return
        }
        const data = await res.json()
        if (data.authenticated === true || data.requireLogin === false) {
          if (onSuccess) {
            onSuccess()
          } else {
            window.location.assign('/dashboard')
          }
          return
        }
        hasPassword = !!data.hasPassword
        authMode = data.authMode || 'password'
        samlConfigured = data.samlConfigured === true
        samlLoginLabel = data.samlLoginLabel || 'Sign in with SAML SSO'
        // The form only exists once hasPassword has left null, so focus it as
        // soon as the state that reveals it has been applied.
        tick().then(focusPasswordField)
      })
      .catch(() => {
        clearTimeout(timeoutId)
        hasPassword = true
        tick().then(focusPasswordField)
      })
  })

  // Focus the field the user has to type into, once the form is on screen.
  //
  // The `autofocus` attribute was the obvious way to do this and it warned in
  // the console: "Autofocus processing was blocked because a document already
  // has a focused element." Reached from /dashboard without a session the app
  // mounts this view beside the page it was already showing, and the browser
  // resolves autofocus per document — the body had already taken focus, so the
  // attribute was refused. Asking for focus after mount gets the same result
  // without asking the browser to arbitrate.
  function focusPasswordField() {
    document.querySelector<HTMLElement>('#login-password')?.focus()
  }

  type LoginFailure = Error & {
    retryAfter?: number
    resetHint?: string
    mustChangePassword?: boolean
  }

  async function handleSubmit(e: SubmitEvent) {
    e.preventDefault()
    if (!password.trim() || isLoading || retryAfter > 0) return

    isLoading = true
    errorMessage = ''
    resetHint = ''

    try {
      const res = await api.login(password)
      if (res.success) {
        if (onSuccess) {
          onSuccess()
        } else {
          window.location.assign('/dashboard')
        }
      } else {
        errorMessage = res.error || 'Invalid password'
      }
    } catch (err: unknown) {
      const failure = err as LoginFailure
      if (failure?.mustChangePassword) {
        // Remote fresh install on the well-known default: rotate first. The
        // login attempt never issues a session, so set the new password from
        // the local host (or set INITIAL_PASSWORD) before retrying.
        mustChange = true
        errorMessage = err instanceof Error ? err.message : 'Default password must be changed before remote access.'
      } else {
        errorMessage = err instanceof Error ? err.message : 'Invalid password'
        if (typeof failure?.retryAfter === 'number') retryAfter = failure.retryAfter
        if (typeof failure?.resetHint === 'string') resetHint = failure.resetHint
      }
    } finally {
      isLoading = false
    }
  }

  // Force a new password before entering the dashboard (default + remote).
  async function handleSetNewPassword(e: SubmitEvent) {
    e.preventDefault()
    if (!newPassword || isLoading) return

    isLoading = true
    errorMessage = ''

    try {
      const res = await api.login(password, newPassword)
      if (res.success) {
        if (onSuccess) {
          onSuccess()
        } else {
          window.location.assign('/dashboard')
        }
      } else {
        errorMessage = res.error || 'Failed to set password'
      }
    } catch (err: unknown) {
      errorMessage = err instanceof Error ? err.message : 'Failed to set password'
    } finally {
      isLoading = false
    }
  }

  function handleSamlLogin() {
    window.location.href = '/api/auth/saml/start'
  }

  const isSsoEnabled = $derived(['sso', 'saml', 'both'].includes(authMode))
  const samlAvailable = $derived(isSsoEnabled && samlConfigured)
  const ssoAvailable = $derived(samlAvailable)
  const passwordAvailable = $derived(authMode === 'password' || authMode === 'both' || !ssoAvailable)
</script>

<div class="min-h-screen flex items-center justify-center bg-bg p-4 relative overflow-hidden">
  <div class="landing-grid absolute inset-0 pointer-events-none" aria-hidden="true"></div>

  <div class="relative z-10 w-full max-w-md">
    {#if hasPassword === null}
      <div class="text-center">
        <div class="inline-block animate-spin rounded-full h-8 w-8 border-b-2 border-primary"></div>
        <p class="mt-4 font-body text-sm text-text-muted">Loading...</p>
      </div>
    {:else}
      <div class="text-center mb-8 flex flex-col items-center">
        <div class="size-14 rounded-brand-lg bg-surface border border-border flex items-center justify-center p-2.5 mb-4">
          <img src="/favicon.svg" alt="AxonRouter-Go" class="w-full h-full object-contain" />
        </div>
        <h1 class="text-3xl font-bold text-text-main mb-2">AxonRouter-Go</h1>
        <p class="text-text-muted">
          {#if samlAvailable}
            Sign in with SAML 2.0 Single Sign-On
          {:else}
            Enter your password to access the dashboard
          {/if}
        </p>
      </div>

      <div class="bg-surface border border-border rounded-brand-lg shadow-[var(--shadow-elevated)] p-6">
        {#if mustChange}
          <form onsubmit={handleSetNewPassword} class="flex flex-col gap-4">
            <p class="text-sm text-warning text-center">
              Set a new password before accessing the dashboard remotely.
            </p>
            <div class="flex flex-col gap-2">
              <label for="login-new-password" class="text-sm font-medium text-text-main">New password</label>
              <input
                id="login-new-password"
                type="password"
                placeholder="Enter new password"
                bind:value={newPassword}
                required
                data-login-focus
                class="w-full py-2.5 px-3 text-sm text-text-main bg-surface rounded-sm border border-border placeholder:text-text-muted/60 focus:outline-none focus:border-primary/60 focus:ring-2 focus:ring-primary/15 transition-colors"
              />
              {#if errorMessage}
                <p class="text-xs text-danger">{errorMessage}</p>
              {/if}
            </div>
            <button
              type="submit"
              disabled={isLoading || !newPassword}
              class="w-full h-9 px-4 text-sm rounded-sm font-medium bg-primary hover:bg-primary-hover text-white disabled:bg-surface-3 disabled:text-text-muted disabled:cursor-not-allowed transition-colors flex items-center justify-center gap-2 cursor-pointer"
            >
              {#if isLoading}
                <span class="inline-block animate-spin rounded-full h-4 w-4 border-2 border-white/20 border-t-white"></span>
                <span>Setting password...</span>
              {:else}
                <span>Set password</span>
              {/if}
            </button>
          </form>
        {:else}
          <div class="flex flex-col gap-4">
            {#if samlAvailable}
              <button
                type="button"
                onclick={handleSamlLogin}
                class="w-full h-9 px-4 text-sm rounded-sm font-medium bg-primary hover:bg-primary-hover text-white transition-colors cursor-pointer"
              >
                {samlLoginLabel}
              </button>
            {/if}

            {#if ssoAvailable && passwordAvailable}
              <div class="h-px bg-border"></div>
            {/if}

            {#if passwordAvailable}
              <form onsubmit={handleSubmit} class="flex flex-col gap-4">
                {#if isSsoEnabled && !ssoAvailable}
                  <p class="text-xs text-warning text-center">
                    SAML SSO login is enabled, but configuration is incomplete. Password login is still available for recovery.
                  </p>
                {/if}

                {#if authMode === 'both' && ssoAvailable}
                  <p class="text-xs text-text-muted text-center">
                    Password and SAML SSO login are both enabled.
                  </p>
                {/if}

                <div class="flex flex-col gap-2">
                  <label for="login-password" class="text-sm font-medium text-text-main">Password</label>
                  <div class="relative">
                    <input
                      id="login-password"
                      type={showPassword ? 'text' : 'password'}
                      placeholder="Enter password"
                      bind:value={password}
                      required
                      data-login-focus
                      class="w-full py-2.5 px-3 pr-10 text-sm text-text-main bg-surface rounded-sm border border-border placeholder:text-text-muted/60 focus:outline-none focus:border-primary/60 focus:ring-2 focus:ring-primary/15 transition-colors"
                    />
                    <button
                      type="button"
                      onclick={() => (showPassword = !showPassword)}
                      class="absolute inset-y-0 right-0 flex items-center pr-3 text-text-muted hover:text-text-main transition-colors cursor-pointer"
                      aria-label={showPassword ? 'Hide password' : 'Show password'}
                    >
                      <span class="material-symbols-outlined text-[20px]">
                        {showPassword ? 'visibility_off' : 'visibility'}
                      </span>
                    </button>
                  </div>
                  {#if errorMessage}
                    <p class="text-xs text-danger">{errorMessage}</p>
                  {/if}
                  {#if retryAfter > 0}
                    <p class="text-xs text-warning">
                      Locked. Retry in <span class="font-mono">{retryAfter}s</span>.
                    </p>
                  {/if}
                  {#if resetHint}
                    <p class="text-xs text-text-muted">{resetHint}</p>
                  {/if}
                </div>

                <button
                  type="submit"
                  disabled={isLoading || !password || retryAfter > 0}
                  class="w-full h-9 px-4 text-sm rounded-sm font-medium bg-primary hover:bg-primary-hover text-white disabled:bg-surface-3 disabled:text-text-muted disabled:cursor-not-allowed transition-colors flex items-center justify-center gap-2 cursor-pointer"
                >
                  {#if isLoading}
                    <span class="inline-block animate-spin rounded-full h-4 w-4 border-2 border-white/20 border-t-white"></span>
                    <span>Logging in...</span>
                  {:else if retryAfter > 0}
                    <span>Wait {retryAfter}s</span>
                  {:else}
                    <span>Login</span>
                  {/if}
                </button>

                <p class="text-xs text-center text-text-muted mt-2">
                  Default password is <code class="bg-surface-2 px-1.5 py-0.5 rounded text-text-main font-mono">123456</code>
                </p>
                {#if hasPassword === false}
                  <p class="text-xs text-center text-warning">
                    Security risk: no password set. You will be asked to set one when logging in remotely.
                  </p>
                {/if}
              </form>
            {:else if errorMessage}
              <p class="text-xs text-danger">{errorMessage}</p>
            {/if}
          </div>
        {/if}
      </div>

      <div class="mt-4 flex justify-center">
        <a
          href="https://github.com/RMz17X/AxonRouter-Go"
          target="_blank"
          rel="noopener noreferrer"
          class="inline-flex items-center gap-1.5 text-xs text-text-muted hover:text-text-main transition-colors"
        >
          <svg class="size-4" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
            <path fill-rule="evenodd" clip-rule="evenodd" d="M12 2C6.477 2 2 6.484 2 12.017c0 4.425 2.865 8.18 6.839 9.504.5.092.682-.217.682-.483 0-.237-.008-.868-.013-1.703-2.782.605-3.369-1.343-3.369-1.343-.454-1.158-1.11-1.466-1.11-1.466-.908-.62.069-.608.069-.608 1.003.07 1.53 1.032 1.53 1.032.892 1.53 2.341 1.088 2.91.832.092-.647.35-1.088.636-1.338-2.22-.253-4.555-1.113-4.555-4.951 0-1.093.39-1.988 1.029-2.688-.103-.253-.446-1.272.098-2.65 0 0 .84-.27 2.75 1.026A9.564 9.564 0 0112 6.844c.85.004 1.705.115 2.504.337 1.909-1.296 2.747-1.027 2.747-1.027.546 1.379.202 2.398.1 2.651.64.7 1.028 1.595 1.028 2.688 0 3.848-2.339 4.695-4.566 4.943.359.309.678.92.678 1.855 0 1.338-.012 2.419-.012 2.747 0 .268.18.58.688.482A10.019 10.019 0 0022 12.017C22 6.484 17.522 2 12 2z" />
          </svg>
          <span>GitHub</span>
        </a>
      </div>
    {/if}
  </div>
</div>
