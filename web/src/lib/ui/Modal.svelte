<script module lang="ts">
  let openModals = 0
  let previousOverflow = ''
</script>

<script lang="ts">
  // Port of decolua/9router src/shared/components/Modal.js
  import type { Snippet } from 'svelte'
  import { pushEscapeHandler } from './escapeStack'

  let {
    isOpen = false,
    onClose,
    title = '',
    icon = '',
    size = 'md',
    closeOnOverlay = true,
    labelledBy,
    class: klass = '',
    children,
    footer
  }: {
    isOpen?: boolean
    onClose?: () => void
    title?: string
    icon?: string
    size?: 'sm' | 'md' | 'lg' | 'xl' | 'full'
    closeOnOverlay?: boolean
    labelledBy?: string
    class?: string
    children?: Snippet
    footer?: Snippet
  } = $props()

  const sizes = {
    sm: 'max-w-sm',
    md: 'max-w-md',
    lg: 'max-w-lg',
    xl: 'max-w-xl',
    full: 'max-w-4xl'
  }

  const titleId = $props.id()
  let panel: HTMLDivElement | undefined = $state()

  $effect(() => {
    if (!isOpen || !panel) return
    const dialog = panel
    const trigger = document.activeElement
    if (openModals++ === 0) {
      previousOverflow = document.body.style.overflow
      document.body.style.overflow = 'hidden'
    }
    if (!dialog.contains(trigger)) dialog.focus()

    return () => {
      if (--openModals === 0) document.body.style.overflow = previousOverflow
      if (trigger instanceof HTMLElement && trigger !== document.body) {
        queueMicrotask(() => {
          if (trigger.isConnected && document.activeElement === document.body) trigger.focus()
        })
      }
    }
  })

  function keepTabInside(event: KeyboardEvent) {
    if (event.key !== 'Tab' || event.defaultPrevented || !panel) return
    const controls = [...panel.querySelectorAll<HTMLElement>(
      'a[href], button, input, select, textarea, summary, [contenteditable="true"], [tabindex]'
    )].filter((el) => el.tabIndex >= 0 && !el.matches(':disabled') && el.getClientRects().length
      && getComputedStyle(el).visibility === 'visible')
    const first = controls[0]
    const last = controls.at(-1)
    const active = document.activeElement
    if (!first || (event.shiftKey && (active === panel || active === first))
      || (!event.shiftKey && active === last)) {
      event.preventDefault()
      const destination = event.shiftKey ? last : first
      destination?.focus()
    }
  }

  // Escape closes only the topmost dialog, so a dialog opened over this one
  // (a picker, a confirm) is dismissed without taking this one with it.
  $effect(() => {
    if (!isOpen) return
    return pushEscapeHandler(() => onClose?.())
  })
</script>

{#if isOpen}
  <div class="fixed inset-0 z-[100] flex items-center justify-center p-4">
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px] fade-in"
      onclick={closeOnOverlay ? () => onClose?.() : undefined}
      role="presentation"
    ></div>

    <div
      bind:this={panel}
      role="dialog"
      aria-modal="true"
      aria-labelledby={title ? titleId : labelledBy}
      tabindex="-1"
      onkeydown={keepTabInside}
      class="relative flex max-h-full w-full flex-col rounded-[14px] border border-border-subtle bg-surface shadow-[var(--shadow-elev)] outline-none fade-in {sizes[size]} {klass}"
    >
      {#if title}
        <header class="flex shrink-0 items-center justify-between gap-3 border-b border-border-subtle px-4 py-2 sm:px-6">
          <h2 id={titleId} class="flex min-w-0 items-center gap-2 text-base font-semibold text-text-main">
            {#if icon}
              <span class="material-symbols-outlined text-[20px] text-brand-500" aria-hidden="true">{icon}</span>
            {/if}
            {title}
          </h2>
          {#if onClose}
            <button type="button" aria-label="Close" onclick={onClose} class="inline-flex size-9 shrink-0 items-center justify-center rounded-lg text-text-muted hover:bg-surface-2 hover:text-text-main">
              <span class="material-symbols-outlined text-[18px]" aria-hidden="true">close</span>
            </button>
          {/if}
        </header>
      {/if}

      <div class="min-h-0 overflow-y-auto p-6 custom-scrollbar">
        {@render children?.()}
      </div>

      {#if footer}
        <div class="flex shrink-0 flex-wrap items-center justify-end gap-3 border-t border-border-subtle p-4 sm:p-6">
          {@render footer()}
        </div>
      {/if}
    </div>
  </div>
{/if}
