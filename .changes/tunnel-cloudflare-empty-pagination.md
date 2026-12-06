### Fixed

- Stop Cloudflare API pagination in `listAllPages` on empty slices (`total_count: 0` or zero appended items) and unpaginated single-page responses instead of looping all 100 pages.
