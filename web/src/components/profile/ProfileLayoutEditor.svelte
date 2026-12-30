<script lang="ts">
  import { PanelLeft, Sliders } from 'lucide-svelte'
  import Card from '../../lib/ui/Card.svelte'
  import Toggle from '../../lib/ui/Toggle.svelte'
  import {
    ALWAYS_VISIBLE_NAV_IDS,
    NAV_PRESETS,
    activeNavPreset,
    arrangedNavGroups,
    dropNavEntry,
    moveNavEntry,
    navPresetHidden,
    setNavVisible,
    type NavEntry,
    type NavPreset,
  } from '../../lib/nav'
  import {
    USAGE_PANEL_FIXED_POSITION,
    USAGE_PANEL_GROUPS,
    USAGE_PANEL_ORDERABLE_GROUPS,
    USAGE_PANEL_PRESETS,
    type UsagePanelGroupId,
    type UsagePanelId,
    type UsagePanelPreset,
    activeUsagePreset,
    applyUsagePreset,
    isPanelVisible,
    movePanel,
    panelOrder,
    resetPanelOrder,
    sendPanelTo,
    setPanelVisible,
  } from '../../lib/usagePanel.svelte'
  import { isDetailsExpandedByDefault, setDetailsExpandedByDefault } from '../../lib/displayPrefs'

  interface Props {
    advancedSettings: boolean
    hiddenNav?: string[]
    navOrder?: string[]
    onDirty: () => void
  }

  let {
    advancedSettings,
    hiddenNav = $bindable([]),
    navOrder = $bindable([]),
    onDirty,
  }: Props = $props()

  let detailsExpanded = $state(isDetailsExpandedByDefault())

  let panelPreset = $derived(activeUsagePreset())
  let panelHint = $derived(
    USAGE_PANEL_PRESETS.find((p) => p.id === panelPreset)?.hint ?? 'Custom selection'
  )

  let navPreset = $derived(activeNavPreset(hiddenNav))
  let navPresetHint = $derived(
    NAV_PRESETS.find((preset) => preset.id === navPreset)?.hint ?? 'A selection of your own'
  )

  // Drag-and-drop arrangement, shared by the Usage panel list and the sidebar
  // list. A row's handle is the drag source and the row is the drop target, so a
  // drag never starts from the toggle; the arrows stay as the keyboard path,
  // since a drag has no keyboard equivalent. Both write the same draft, so one
  // Save covers either — and a drag that started in one list cannot land in the
  // other, which is what `zone` is for.
  type DragZone = 'panel' | 'nav'
  let dragZone = $state<DragZone | null>(null)
  let dragGroup = $state<UsagePanelGroupId | null>(null)
  let dragId = $state<string | null>(null)
  let dragTarget = $state<{ id: string; before: boolean } | null>(null)

  function startRowDrag(
    event: DragEvent,
    zone: DragZone,
    id: string,
    group: UsagePanelGroupId | null = null
  ) {
    dragZone = zone
    dragGroup = group
    dragId = id
    dragTarget = null
    if (event.dataTransfer) {
      event.dataTransfer.effectAllowed = 'move'
      event.dataTransfer.setData('text/plain', id)
    }
  }

  // Which half of the row the pointer is over decides whether the row lands above
  // or below it, which is the only drop feedback the list needs.
  function trackRowDrop(
    event: DragEvent,
    zone: DragZone,
    id: string,
    group: UsagePanelGroupId | null = null
  ) {
    if (dragZone !== zone || !dragId || dragId === id) return
    // The Usage list is drawn one section at a time, and a panel belongs to its
    // section: a drop across sections has no destination.
    if (zone === 'panel' && group !== dragGroup) return
    event.preventDefault()
    if (event.dataTransfer) event.dataTransfer.dropEffect = 'move'
    const rect = (event.currentTarget as HTMLElement).getBoundingClientRect()
    dragTarget = { id, before: event.clientY < rect.top + rect.height / 2 }
  }

  function leaveRowDrop(event: DragEvent, id: string) {
    const row = event.currentTarget as HTMLElement
    if (dragTarget?.id === id && !row.contains(event.relatedTarget as Node | null)) dragTarget = null
  }

  function dropOnRow(
    event: DragEvent,
    zone: DragZone,
    id: string,
    group: UsagePanelGroupId | null = null
  ) {
    if (dragZone !== zone || !dragId) return
    if (zone === 'panel' && group !== dragGroup) return
    event.preventDefault()
    const before = dragTarget?.id === id ? dragTarget.before : true
    if (zone === 'panel' && dragGroup) {
      sendPanelTo(dragGroup, dragId as UsagePanelId, id as UsagePanelId, before)
    }
    if (zone === 'nav') navOrder = dropNavEntry(navOrder, dragId, id, before)
    endRowDrag()
    onDirty()
  }

  function endRowDrag() {
    dragZone = null
    dragGroup = null
    dragId = null
    dragTarget = null
  }

  // The cards have no Save of their own. A preset, an arrow, a drop or a switch
  // inside them is not a form field, so each edit raises the settings reminder
  // itself — the same one a settings input raises through the form handler.
  function markLayoutEdit(apply: () => void) {
    apply()
    onDirty()
  }
</script>

    {#if advancedSettings}
    <!-- SECTION: Sidebar. Which entries this deployment draws, and in what order
         they sit, folded behind the Display switch with the Usage panel card: both
         are arrangement surfaces rather than day-to-day preferences. Both facts
         ride the one server-side navVisibility value, so a single Save publishes
         them; the preset fills the switches and leaves the arrangement where the
         operator put it. -->
    <Card padding="md" class="space-y-4">
      <div class="flex items-center justify-between gap-2 pb-2 border-b border-border">
        <div class="flex items-center gap-2">
          <PanelLeft class="w-4 h-4 text-brand-500" />
          <h2 class="text-sm font-bold text-text-main">Sidebar</h2>
        </div>
        <button
          type="button"
          onclick={() => markLayoutEdit(() => (navOrder = []))}
          class="text-[10px] font-medium text-text-muted transition-colors hover:text-text-main cursor-pointer"
        >
          Reset order
        </button>
      </div>

      <div class="space-y-2">
        <div class="space-y-1">
          <label class="text-[11px] font-medium text-text-muted" for="sidebar-preset">Preset</label>
          <select
            id="sidebar-preset"
            value={navPreset}
            title={navPresetHint}
            onchange={(event) =>
              markLayoutEdit(() =>
                (hiddenNav = navPresetHidden(
                  (event.currentTarget as HTMLSelectElement).value as NavPreset
                ))
              )}
            class="w-full rounded-lg border border-border bg-surface-2 px-2.5 py-1.5 text-xs text-text-main focus:border-brand-500 focus:outline-none"
          >
            <!-- Shown only while the switches match no preset: a selection of
                 one's own is a state to read, not one to pick. -->
            <option value="custom" disabled>Custom</option>
            {#each NAV_PRESETS as preset (preset.id)}
              <option value={preset.id} title={preset.hint}>{preset.label}</option>
            {/each}
          </select>
          <p class="text-[11px] text-text-subtle">{navPresetHint}</p>
        </div>

        {#snippet navRow(entry: NavEntry, siblings: NavEntry[])}
          {@const index = siblings.findIndex((candidate) => candidate.id === entry.id)}
          <div
            class="relative flex items-center justify-between gap-3 rounded-md px-1 py-1 {dragZone ===
            'nav' && dragId === entry.id
              ? 'opacity-40'
              : ''}"
            ondragover={(event) => trackRowDrop(event, 'nav', entry.id)}
            ondragleave={(event) => leaveRowDrop(event, entry.id)}
            ondrop={(event) => dropOnRow(event, 'nav', entry.id)}
          >
            {#if dragTarget?.id === entry.id && dragId !== entry.id}
              <div
                class="pointer-events-none absolute inset-x-0 h-0.5 bg-primary {dragTarget?.before
                  ? 'top-0'
                  : 'bottom-0'}"
              ></div>
            {/if}
            <div class="flex min-w-0 items-center gap-1.5">
              <span
                class="material-symbols-outlined cursor-grab text-[14px] text-text-subtle active:cursor-grabbing"
                title="Drag to reorder"
                aria-hidden="true"
                draggable="true"
                ondragstart={(event) => startRowDrag(event, 'nav', entry.id)}
                ondragend={endRowDrag}>drag_indicator</span
              >
              <p class="min-w-0 truncate text-xs text-text-main">{entry.label}</p>
            </div>
            <div class="flex items-center gap-2">
              <div class="flex items-center gap-0.5">
                <button
                  type="button"
                  title="Move up"
                  aria-label="Move {entry.label} up"
                  disabled={index === 0}
                  onclick={() =>
                    markLayoutEdit(() => (navOrder = moveNavEntry(navOrder, entry.id, -1)))}
                  class="rounded p-0.5 text-text-muted transition-colors hover:text-text-main disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                >
                  <span class="material-symbols-outlined text-[14px]">arrow_upward</span>
                </button>
                <button
                  type="button"
                  title="Move down"
                  aria-label="Move {entry.label} down"
                  disabled={index === siblings.length - 1}
                  onclick={() =>
                    markLayoutEdit(() => (navOrder = moveNavEntry(navOrder, entry.id, 1)))}
                  class="rounded p-0.5 text-text-muted transition-colors hover:text-text-main disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                >
                  <span class="material-symbols-outlined text-[14px]">arrow_downward</span>
                </button>
              </div>
              <Toggle
                checked={!hiddenNav.includes(entry.id)}
                disabled={ALWAYS_VISIBLE_NAV_IDS.includes(entry.id)}
                title={ALWAYS_VISIBLE_NAV_IDS.includes(entry.id)
                  ? 'Always visible: this is the page the panel lives on'
                  : 'Show or hide this entry in the sidebar'}
                size="sm"
                label="{entry.label} in the sidebar"
                onChange={(val: boolean) => {
                  markLayoutEdit(() => (hiddenNav = setNavVisible(hiddenNav, entry.id, val)))
                }}
              />
            </div>
          </div>
        {/snippet}

        {#each arrangedNavGroups(navOrder) as group (group.id)}
          <div class="space-y-1">
            {#if group.label}
              <p class="text-[10px] font-semibold uppercase tracking-wider text-text-subtle">
                {group.label}
              </p>
            {/if}
            {#each group.entries as entry (entry.id)}
              {@render navRow(entry, group.entries)}
              {#if entry.kind === 'accordion'}
                <div class="ml-4 space-y-1 border-l border-border-subtle pl-2">
                  {#each entry.children as child (child.id)}
                    {@render navRow(child, entry.children)}
                  {/each}
                </div>
              {/if}
            {/each}
          </div>
        {/each}
      </div>
    </Card>
    {/if}
    {#if advancedSettings}
    <!-- SECTION: Usage dashboard. Per-panel visibility and arrangement for every
         Usage section (Overview, Details, Cache Analytics, Compression
         Analytics), folded away with the rest of the advanced settings: the
         arrangement keeps driving the Usage page while the card is hidden. It has
         no Save of its own on purpose — the presets, the toggles, the arrows and a
         drag all raise the global reminder, and the global Save writes the
         arrangement with the rest of the form. -->
    <Card padding="md" class="space-y-4">
      <div class="flex items-center justify-between gap-2 pb-2 border-b border-border">
        <div class="flex items-center gap-2">
          <Sliders class="w-4 h-4 text-brand-500" />
          <h2 class="text-sm font-bold text-text-main">Usage dashboard</h2>
        </div>
      </div>
      <div class="flex items-center justify-between gap-3">
        <div class="min-w-0">
          <p class="text-xs font-semibold text-text-main">Expand usage details</p>
          <p class="text-[11px] text-text-subtle">
            Activity Heatmap and Node Health open instead of starting collapsed
          </p>
        </div>
        <Toggle
          checked={detailsExpanded}
          size="sm"
          label="Expand usage details"
          onChange={(val: boolean) => {
            setDetailsExpandedByDefault(val)
            detailsExpanded = isDetailsExpandedByDefault()
          }}
        />
      </div>
      <div class="space-y-4">
        <div class="space-y-2">
        <div class="space-y-1">
          <label class="text-[11px] font-medium text-text-muted" for="usage-panel-preset">Preset</label>
          <select
            id="usage-panel-preset"
            value={panelPreset}
            title={panelHint}
            onchange={(event) =>
              markLayoutEdit(() =>
                applyUsagePreset((event.currentTarget as HTMLSelectElement).value as UsagePanelPreset)
              )}
            class="w-full rounded-lg border border-border bg-surface-2 px-2.5 py-1.5 text-xs text-text-main focus:border-brand-500 focus:outline-none"
          >
            <!-- Shown only while the toggles match no preset: an arrangement of
                 one's own is a state to read, not one to pick. -->
            <option value="custom" disabled>Custom</option>
            {#each USAGE_PANEL_PRESETS as preset (preset.id)}
              <option value={preset.id} title={preset.hint}>{preset.label}</option>
            {/each}
          </select>
        </div>
          <p class="text-[11px] text-text-subtle">{panelHint}</p>
        </div>
        {#each USAGE_PANEL_GROUPS as group (group.id)}
          {@const orderable = USAGE_PANEL_ORDERABLE_GROUPS.includes(group.id)}
          <div class="space-y-2">
            <div class="flex items-center justify-between gap-2">
              <p class="text-[10px] font-semibold uppercase tracking-wider text-text-subtle">
                {group.label}
              </p>
              {#if orderable}
                <button
                  type="button"
                  onclick={() => markLayoutEdit(() => resetPanelOrder(group.id))}
                  class="text-[10px] font-medium text-text-muted transition-colors hover:text-text-main cursor-pointer"
                >
                  Reset order
                </button>
              {:else}
                <span class="text-[10px] text-text-subtle">Order fixed by the layout</span>
              {/if}
            </div>
            {#each panelOrder(group.id) as itemId, index (itemId)}
              {@const item = group.items.find((candidate) => candidate.id === itemId)}
              {@const fixed = USAGE_PANEL_FIXED_POSITION[itemId]}
              {@const grabbable = orderable && !fixed}
              {@const landing = dragTarget?.id === itemId && dragId !== itemId}
              <div
                class="relative flex items-center justify-between gap-3 rounded-md px-1 py-1 {dragId ===
                itemId
                  ? 'opacity-40'
                  : ''}"
                ondragover={(event) => trackRowDrop(event, 'panel', itemId, group.id)}
                ondragleave={(event) => leaveRowDrop(event, itemId)}
                ondrop={(event) => dropOnRow(event, 'panel', itemId, group.id)}
              >
                {#if landing}
                  <div
                    class="pointer-events-none absolute inset-x-0 h-0.5 bg-primary {dragTarget?.before
                      ? 'top-0'
                      : 'bottom-0'}"
                  ></div>
                {/if}
                <div class="flex min-w-0 items-center gap-1.5">
                  {#if grabbable}
                    <span
                      class="material-symbols-outlined cursor-grab text-[14px] text-text-subtle active:cursor-grabbing"
                      title="Drag to reorder"
                      aria-hidden="true"
                      draggable="true"
                      ondragstart={(event) => startRowDrag(event, 'panel', itemId, group.id)}
                      ondragend={endRowDrag}>drag_indicator</span
                    >
                  {/if}
                  <p class="min-w-0 text-xs text-text-main">{item?.label}</p>
                </div>
                <div class="flex items-center gap-2">
                  {#if orderable}
                    <div class="flex items-center gap-0.5">
                      <button
                        type="button"
                        title={fixed ?? 'Move up'}
                        aria-label="Move {item?.label} up"
                        disabled={Boolean(fixed) || index === 0}
                        onclick={() => markLayoutEdit(() => movePanel(group.id, itemId, -1))}
                        class="rounded p-0.5 text-text-muted transition-colors hover:text-text-main disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                      >
                        <span class="material-symbols-outlined text-[14px]">arrow_upward</span>
                      </button>
                      <button
                        type="button"
                        title={fixed ?? 'Move down'}
                        aria-label="Move {item?.label} down"
                        disabled={Boolean(fixed) || index === panelOrder(group.id).length - 1}
                        onclick={() => markLayoutEdit(() => movePanel(group.id, itemId, 1))}
                        class="rounded p-0.5 text-text-muted transition-colors hover:text-text-main disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                      >
                        <span class="material-symbols-outlined text-[14px]">arrow_downward</span>
                      </button>
                    </div>
                  {/if}
                  <Toggle
                    checked={isPanelVisible(itemId)}
                    size="sm"
                    label={item?.label ?? itemId}
                    onChange={(val: boolean) => setPanelVisible(itemId, val)}
                  />
                </div>
              </div>
            {/each}
          </div>
        {/each}
      </div>
    </Card>
    {/if}
