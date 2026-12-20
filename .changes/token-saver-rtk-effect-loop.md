### fix(web): break Svelte $effect loop when syncing rtkCategories

- Stop spreading the reactive `$state` `rtkCategories` inside `$effect` (and `onMount`) in `TokenSaverRtk.svelte`, merging `DEFAULT_RTK_CATEGORIES` with `settings.rtkCategories` instead so writing `rtkCategories` no longer re-triggers `effect_update_depth_exceeded`.
- Add a compiled-module regression test (`TokenSaverRtk.test.ts`) verifying the sync `$effect` does not read `rtkCategories` or `rtkFilters`.
- Verified with `bun test src`, `bun run build`, and `bun run ratchet:svelte`.
