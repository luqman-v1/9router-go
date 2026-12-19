<script lang="ts">
  import { api } from '../api/client'
  import type { TrustEvent } from '../api/client'
  import ProviderIcon from './connections/ProviderIcon.svelte'
  import ChangelogModal from './ChangelogModal.svelte'
  import Menu from '../lib/ui/Menu.svelte'
  import MenuItem from '../lib/ui/MenuItem.svelte'
  import { type ActiveTab } from '../lib/router'
  import { promptInstall, subscribeInstallPrompt } from '../lib/pwa'

  let {
    activeTab = 'endpoint',
    pageTitle,
    pageDescription,
    selectedProvider = null,
    onBackToProviders,
    onMenuClick,
    onLogout,
    onOpenSearch,
    requireLogin = false,
  }: {
    activeTab?: ActiveTab
    pageTitle?: string
    pageDescription?: string
    selectedProvider?: { id: string; name: string; icon: string } | null
    onBackToProviders?: () => void
    onMenuClick?: () => void
    onLogout?: () => void
    onOpenSearch?: () => void
    requireLogin?: boolean
  } = $props()

  // The group invite rotates. Everything user-facing points at the redirect
  // page instead, so a revoked link is repaired by editing site/tg.html alone
  // and every already-installed dashboard follows the new one.
  const TELEGRAM_GROUP_URL = 'https://luqman-v1.github.io/9router-go/tg'

  // Theme state
  let isDark = $state(true)
  let isDonateOpen = $state(false)
  let isChangelogOpen = $state(false)
  let isLogoutNoticeOpen = $state(false)
  let logoutNoticeButton: HTMLButtonElement | undefined = $state()
  let canInstall = $state(false)

  // Trust inbox (issue #2664): the bell polls the durable notification list;
  // unread events badge the icon and the panel lists them. 30s cadence: the
  // producers emit on condition changes, not per event, so faster polling
  // only burns the small box the gateway runs on.
  let notifOpen = $state(false)
  let notifEvents = $state<TrustEvent[]>([])
  let notifUnread = $state(0)

  async function refreshNotifications() {
    try {
      const res = await api.getNotifications()
      notifEvents = res.events
      notifUnread = res.unread
    } catch {
      // The badge keeps its last known count; a poll failure is not a state
      // change worth surfacing over the page the operator is reading.
    }
  }

  async function toggleNotifications() {
    notifOpen = !notifOpen
    await refreshNotifications()
  }

  async function markEventRead(id: number) {
    try {
      await api.notificationAction({ action: 'read', id })
      await refreshNotifications()
    } catch {}
  }

  async function markAllNotificationsRead() {
    try {
      await api.notificationAction({ action: 'read-all' })
      await refreshNotifications()
    } catch {}
  }

  async function clearNotificationSubject(ev: TrustEvent) {
    if (!ev.subject) return
    try {
      await api.notificationAction({ action: 'clear-subject', kind: ev.kind, subject: ev.subject })
      await refreshNotifications()
    } catch {}
  }

  $effect(() => {
    refreshNotifications()
    const timer = setInterval(refreshNotifications, 30_000)
    return () => clearInterval(timer)
  })

  $effect(() => {
    return subscribeInstallPrompt((available) => {
      canInstall = available
    })
  })
  // Move focus into the dialog so keyboard and screen-reader users land on the
  // explanation rather than the menu trigger that opened it.
  $effect(() => {
    if (isLogoutNoticeOpen) logoutNoticeButton?.focus()
  })

  $effect(() => {
    if (typeof window !== 'undefined') {
      const stored = localStorage.getItem('9router-theme') || localStorage.getItem('theme')
      if (stored === 'light') {
        isDark = false
      } else if (stored === 'dark') {
        isDark = true
      } else {
        isDark = document.documentElement.classList.contains('dark')
      }
      applyTheme(isDark)
    }
  })

  function applyTheme(dark: boolean) {
    document.documentElement.classList.toggle('dark', dark)
    document.documentElement.classList.toggle('light', !dark)
    localStorage.setItem('9router-theme', dark ? 'dark' : 'light')
    localStorage.setItem('theme', dark ? 'dark' : 'light')
  }

  function toggleTheme() {
    isDark = !isDark
    applyTheme(isDark)
  }

  async function handleLogout() {
    // With Require login off there is no server session to end: the login view
    // would see requireLogin=false and bounce straight back here. Say so where
    // the click happened instead of looking like a failed logout (issue #1218).
    if (!requireLogin) {
      isLogoutNoticeOpen = true
      return
    }
    try {
      await api.logout()
    } catch {}
    if (onLogout) {
      onLogout()
    } else {
      window.location.assign('/login')
    }
  }

  // Dynamic route meta matching upstream layout
  interface RouteMeta {
    title: string
    description: string
    icon: string
  }

  const routeMetaMap: Record<string, RouteMeta> = {
    endpoint: {
      title: 'Endpoint',
      description: 'API endpoint configuration',
      icon: 'api',
    },
    keys: {
      title: 'CLI Tools',
      description: 'Configure CLI tools',
      icon: 'terminal',
    },
    connections: {
      title: 'Providers',
      description: 'Manage your AI provider connections',
      icon: 'dns',
    },
    combos: {
      title: 'Combos',
      description: 'Model combos with fallback',
      icon: 'layers',
    },
    analytics: {
      title: 'Usage & Analytics',
      description: 'Monitor your API usage, token consumption, and request logs',
      icon: 'bar_chart',
    },
    quota: {
      title: 'Quota Tracker',
      description: 'Track and manage your API quota limits',
      icon: 'data_usage',
    },
    'token-saver': {
      title: 'Token Saver',
      description: 'Compress prompts and outputs to save tokens',
      icon: 'savings',
    },
    'cli-tools': {
      title: 'CLI Tools',
      description: 'Configure CLI tools',
      icon: 'terminal',
    },
    'media-embedding': {
      title: 'Embedding',
      description: 'Manage your Embedding providers',
      icon: 'data_array',
    },
    'media-image': {
      title: 'Text to Image',
      description: 'Manage your Text to Image providers',
      icon: 'brush',
    },
    'media-tts': {
      title: 'Text To Speech',
      description: 'Manage your Text To Speech providers',
      icon: 'record_voice_over',
    },
    'media-stt': {
      title: 'Speech To Text',
      description: 'Manage your Speech To Text providers',
      icon: 'mic',
    },
    'media-video': {
      title: 'Video',
      description: 'Manage your Video providers',
      icon: 'movie',
    },
    'media-web': {
      title: 'Web Fetch & Search',
      description: 'Configure web search and scrape tools',
      icon: 'travel_explore',
    },
    'proxy-pools': {
      title: 'Proxy Pools',
      description: 'Manage your proxy pool configurations',
      icon: 'lan',
    },
    skills: {
      title: 'Agent Skills',
      description: 'Copy a link and paste to your AI to use 9router-go — no install needed',
      icon: 'extension',
    },
    'console-log': {
      title: 'Console Log',
      description: 'Live server console output',
      icon: 'terminal',
    },
    terminal: {
      title: 'Console Log',
      description: 'Live server console output',
      icon: 'terminal',
    },
    jailbreak: {
      title: 'Persona',
      description: 'Per-model system-prompt injection and Gemini safety bypass',
      icon: 'masks',
    },
    settings: {
      title: 'Settings',
      description: 'Manage your preferences',
      icon: 'settings',
    },
    security: {
      title: 'Security',
      description: 'Encrypt provider credentials at rest and scan prompts before dispatch',
      icon: 'shield_lock',
    },
    plans: {
      title: 'Plans',
      description: 'Per-key quota plans and policy resolution',
      icon: 'contract',
    },
    login: {
      title: 'Login',
      description: 'Authentication',
      icon: 'lock',
    },
  }

  let currentMeta = $derived(
    routeMetaMap[activeTab] || {
      title: pageTitle || 'Dashboard',
      description: pageDescription || '',
      icon: 'hub',
    }
  )

  let displayTitle = $derived(pageTitle || currentMeta.title)
  let displayDescription = $derived(
    pageDescription !== undefined ? pageDescription : currentMeta.description
  )
</script>

<header
  class="h-16 bg-vibrancy backdrop-blur-xl border-b border-border-subtle px-4 lg:px-8 flex items-center justify-between gap-4 flex-shrink-0 z-20 transition-colors"
>
  <!-- Left: Mobile menu toggle + Dynamic Title & Description -->
  <div class="flex items-center gap-3 min-w-0 flex-1">
    {#if onMenuClick}
      <button
        type="button"
        onclick={onMenuClick}
        class="lg:hidden p-1.5 rounded-lg text-text-muted hover:text-text-main hover:bg-surface-2 transition-colors cursor-pointer"
        aria-label="Toggle menu"
      >
        <span class="material-symbols-outlined text-[22px]">menu</span>
      </button>
    {/if}

    {#if activeTab === 'connections' && selectedProvider}
      <div class="flex items-center gap-2 min-w-0">
        <div class="flex items-center gap-2">
          <button
            type="button"
            onclick={onBackToProviders}
            class="hidden sm:block text-text-muted hover:text-primary transition-colors cursor-pointer text-sm font-normal"
          >
            Providers
          </button>
        </div>
        <div class="flex items-center gap-2 min-w-0">
          <span class="hidden sm:inline material-symbols-outlined text-text-muted text-base">chevron_right</span>
          <div class="flex items-center gap-2 min-w-0">
            <ProviderIcon id={selectedProvider.id} size="sm" />
            <h1 class="text-base lg:text-2xl font-semibold text-text-main tracking-tight truncate">
              {selectedProvider.name}
            </h1>
          </div>
        </div>
      </div>
    {:else}
      <div class="flex items-center gap-2.5 min-w-0">
        <span class="hidden sm:block material-symbols-outlined text-primary text-xl lg:text-2xl flex-shrink-0">
          {currentMeta.icon}
        </span>
        <div class="min-w-0">
          <h1 class="text-base lg:text-lg font-semibold text-text-main truncate leading-tight tracking-tight">
            {displayTitle}
          </h1>
          {#if displayDescription}
            <p class="hidden sm:block text-xs text-text-muted truncate leading-tight mt-0.5">
              {displayDescription}
            </p>
          {/if}
        </div>
      </div>
    {/if}
  </div>

  <!-- Right: one menu. Donate, install, theme, changelog and logout were five
       controls competing for the same strip, and on a phone they wrapped into
       two rows (issue #224). They now live behind a single trigger, which is
       why the separate language dropdown and app-drawer dropdown this file
       used to own are gone. The Language item is gone too: the dashboard ships
       English only, and the item's handler was an empty function, so clicking
       it did nothing (issue #240). -->
  <div class="flex items-center gap-1.5 sm:gap-2 shrink-0">
    <button
      type="button"
      onclick={() => onOpenSearch?.()}
      title="Search models, providers, pages and settings (Ctrl+K)"
      aria-label="Open search"
      class="flex items-center gap-1.5 rounded-lg border border-border bg-surface-2 px-2.5 py-1.5 text-xs text-text-muted transition-colors hover:border-brand-500/40 hover:text-text-main cursor-pointer"
    >
      <span class="material-symbols-outlined text-[16px]">search</span>
      <span class="hidden sm:inline">Search</span>
      <kbd
        class="hidden lg:inline rounded border border-border bg-bg px-1 font-code text-[10px] text-text-subtle"
        >Ctrl K</kbd
      >
    </button>
    <Menu label="Account and display options" triggerIcon="account_circle" minWidth="15rem">
      <MenuItem label="Donate" icon="volunteer_activism" onSelect={() => (isDonateOpen = true)} />

      {#if canInstall}
        <MenuItem label="Install App" icon="install_desktop" onSelect={promptInstall} />
      {/if}

      <div class="my-1 border-t border-border-subtle" role="separator"></div>

      <MenuItem
        label={isDark ? 'Switch to light mode' : 'Switch to dark mode'}
        icon={isDark ? 'light_mode' : 'dark_mode'}
        onSelect={toggleTheme}
      />
      <MenuItem label="Change Log" icon="history" onSelect={() => (isChangelogOpen = true)} />

      <div class="my-1 border-t border-border-subtle" role="separator"></div>

      <MenuItem label="Logout" icon="logout" danger onSelect={handleLogout} />
    </Menu>
    <div class="relative">
      <button
        type="button"
        onclick={toggleNotifications}
        title="Notifications"
        aria-label="Notifications"
        aria-expanded={notifOpen}
        class="relative p-1.5 rounded-lg text-text-muted hover:text-text-main hover:bg-surface-2 transition-colors cursor-pointer"
      >
        <span class="material-symbols-outlined text-[20px]">notifications</span>
        {#if notifUnread > 0}
          <span
            data-testid="notif-unread-badge"
            class="absolute -top-0.5 -right-0.5 min-w-[16px] h-4 px-1 rounded-full bg-brand-500 text-white text-[10px] leading-4 text-center font-medium"
          >
            {notifUnread > 9 ? '9+' : notifUnread}
          </span>
        {/if}
      </button>
      {#if notifOpen}
        <!-- The inbox panel: newest first, level-tinted. An unread event marks
             read on click; a subject-bearing event can also clear its subject,
             which re-arms that producer condition (issue #2664). -->
        <div class="absolute right-0 top-full mt-2 w-80 max-w-[calc(100vw-2rem)] rounded-[14px] border border-border bg-surface shadow-[var(--shadow-elev)] z-50 overflow-hidden">
          <div class="flex items-center justify-between px-3 py-2 border-b border-border-subtle">
            <p class="text-sm font-medium text-text-main">Notifications</p>
            {#if notifUnread > 0}
              <button
                type="button"
                onclick={markAllNotificationsRead}
                class="text-xs text-text-muted hover:text-primary transition-colors cursor-pointer"
              >
                Mark all read
              </button>
            {/if}
          </div>
          <div class="max-h-80 overflow-y-auto">
            {#each notifEvents as ev (ev.id)}
              <div class="px-3 py-2.5 border-b border-border-subtle last:border-0">
                <button
                  type="button"
                  onclick={() => (ev.read ? clearNotificationSubject(ev) : markEventRead(ev.id))}
                  class="w-full text-left cursor-pointer"
                >
                  <div class="flex items-center gap-2">
                    <span
                      class="w-1.5 h-1.5 rounded-full flex-shrink-0 {ev.level === 'critical'
                        ? 'bg-red-500'
                        : ev.level === 'warn'
                          ? 'bg-amber-500'
                          : 'bg-border'}"
                    ></span>
                    <p class="text-sm text-text-main leading-snug truncate {ev.read ? 'opacity-60' : ''}">
                      {ev.title}
                    </p>
                  </div>
                  {#if ev.detail}
                    <p class="text-xs text-text-muted mt-1 leading-snug">{ev.detail}</p>
                  {/if}
                </button>
              </div>
            {:else}
              <p class="px-3 py-6 text-sm text-text-muted text-center">You're all caught up</p>
            {/each}
          </div>
        </div>
      {/if}
    </div>
  </div>
</header>

<!-- Escape closes the modal from anywhere on the page. The handler used to sit
     on the backdrop, which never receives focus, so it never fired; a
     <svelte:window> binding is the only place it actually runs. -->
<svelte:window
  onkeydown={(e) => {
    if (e.key !== 'Escape') return
    isDonateOpen = false
    isLogoutNoticeOpen = false
    notifOpen = false
  }}
/>

<!-- Donate Modal -->
{#if isDonateOpen}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/40 backdrop-blur-sm"
      onclick={() => (isDonateOpen = false)}
      role="button"
      tabindex="-1"
      aria-label="Close background"
    ></div>

    <div
      class="relative w-full max-w-lg bg-surface border border-border-subtle rounded-2xl shadow-2xl p-6 flex flex-col gap-5 z-10 animate-in fade-in zoom-in-95"
    >
      <div class="flex items-center justify-between pb-3 border-b border-border-subtle">
        <h2 class="text-lg font-semibold text-text-main flex items-center gap-2">
          <span class="material-symbols-outlined text-pink-500">volunteer_activism</span>
          Support 9router-go
        </h2>
        <button
          type="button"
          onclick={() => (isDonateOpen = false)}
          class="p-1 rounded-lg text-text-muted hover:text-text-main hover:bg-surface-2 transition-colors cursor-pointer"
          aria-label="Close"
        >
          <span class="material-symbols-outlined text-[20px]">close</span>
        </button>
      </div>

      <p class="text-sm text-text-muted leading-relaxed">
        9router-go is a fast, lightweight and open-source high-throughput AI gateway in Go. If 9router-go saves you time and tokens, consider supporting the project!
      </p>

      <!-- Three destinations, stacked rather than tiled: a 2-column grid leaves
           the third card alone on its own row, and a full-width row per link
           reads as a list, which is what these are. -->
      <div class="flex flex-col gap-2.5">
        <a
          href="https://github.com/luqman-v1/9router-go"
          target="_blank"
          rel="noopener noreferrer"
          class="flex items-center gap-3 p-3.5 rounded-xl border border-border-subtle bg-surface-2 hover:border-brand-500/40 transition-colors group"
        >
          <div class="size-10 rounded-full flex items-center justify-center bg-brand-500/10 text-brand-500">
            <span class="material-symbols-outlined text-[22px]">star</span>
          </div>
          <div class="min-w-0">
            <div class="text-sm font-semibold text-text-main group-hover:text-brand-500 transition-colors">
              GitHub Repository
            </div>
            <div class="text-xs text-text-muted">Star & contribute on GitHub</div>
          </div>
        </a>

        <a
          href="https://github.com/luqman-v1/9router-go/releases"
          target="_blank"
          rel="noopener noreferrer"
          class="flex items-center gap-3 p-3.5 rounded-xl border border-border-subtle bg-surface-2 hover:border-pink-500/40 transition-colors group"
        >
          <div class="size-10 rounded-full flex items-center justify-center bg-pink-500/10 text-pink-500">
            <span class="material-symbols-outlined text-[22px]">rocket_launch</span>
          </div>
          <div class="min-w-0">
            <div class="text-sm font-semibold text-text-main group-hover:text-pink-500 transition-colors">
              Releases & Updates
            </div>
            <div class="text-xs text-text-muted">Latest releases & changelog</div>
          </div>
        </a>

        <!-- Points at the redirect page, not the invite, so a rotated or revoked
             group link is fixed in site/tg.html without shipping a new binary to
             everyone already running one. -->
        <a
          href={TELEGRAM_GROUP_URL}
          target="_blank"
          rel="noopener noreferrer"
          class="flex items-center gap-3 p-3.5 rounded-xl border border-border-subtle bg-surface-2 hover:border-sky-600/50 dark:hover:border-sky-400/50 transition-colors group"
        >
          <div class="size-10 rounded-full flex items-center justify-center bg-sky-500/10 text-sky-600 dark:text-sky-400">
            <span class="material-symbols-outlined text-[22px]">send</span>
          </div>
          <div class="min-w-0">
            <div class="text-sm font-semibold text-text-main group-hover:text-sky-700 dark:group-hover:text-sky-400 transition-colors">
              Telegram Group
            </div>
            <div class="text-xs text-text-muted">Release notes, questions, provider issues</div>
          </div>
        </a>
      </div>

      <div class="flex justify-end pt-2">
        <button
          type="button"
          onclick={() => (isDonateOpen = false)}
          class="px-4 py-2 text-sm rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main font-medium transition-colors cursor-pointer"
        >
          Close
        </button>
      </div>
    </div>
  </div>
{/if}

<!-- Logout with login disabled: there is no session to end. -->
{#if isLogoutNoticeOpen}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/40 backdrop-blur-sm"
      onclick={() => (isLogoutNoticeOpen = false)}
      role="button"
      tabindex="-1"
      aria-label="Close background"
    ></div>

    <div
      class="relative w-full max-w-md bg-surface border border-border-subtle rounded-2xl shadow-2xl p-6 flex flex-col gap-4 z-10 animate-in fade-in zoom-in-95"
      role="dialog"
      aria-modal="true"
      aria-labelledby="logout-notice-title"
      aria-describedby="logout-notice-body"
    >
      <div class="flex items-center justify-between">
        <h2 id="logout-notice-title" class="text-base font-semibold text-text-main flex items-center gap-2">
          <span class="material-symbols-outlined text-amber-500">lock_open</span>
          Login is not required
        </h2>
        <button
          type="button"
          onclick={() => (isLogoutNoticeOpen = false)}
          class="p-1 rounded-lg text-text-muted hover:text-text-main hover:bg-surface-2 transition-colors cursor-pointer"
          aria-label="Close"
        >
          <span class="material-symbols-outlined text-[20px]">close</span>
        </button>
      </div>

      <p id="logout-notice-body" class="text-sm text-text-muted leading-relaxed">
        This dashboard is accessible without an account or session. Logout is unavailable while
        <span class="font-semibold text-text-main">Require login</span> is turned off. You can enable
        password protection in <span class="font-semibold text-text-main">Profile → Security &amp; Password</span>.
      </p>

      <div class="flex justify-end pt-1">
        <button
          bind:this={logoutNoticeButton}
          type="button"
          onclick={() => (isLogoutNoticeOpen = false)}
          class="px-4 py-2 text-sm rounded-lg bg-brand-500 hover:bg-brand-600 text-white font-medium transition-colors cursor-pointer"
        >
          Got it
        </button>
      </div>
    </div>
  </div>
{/if}

<!-- Change Log Modal -->
<ChangelogModal isOpen={isChangelogOpen} onClose={() => (isChangelogOpen = false)} />
