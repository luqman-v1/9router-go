### fix(web): make the Console Log use the full content width

- The main canvas capped every page at `max-w-7xl`, so on a wide monitor the Console Log panel floated in a narrow centered column with large empty space on both sides.
- The Console Log (and its legacy `terminal` route) now opts out of that cap and stretches to the full content width; every other page keeps the centered reading width.
- Verified with `svelte-check` (0 errors) and a full web build served locally.
