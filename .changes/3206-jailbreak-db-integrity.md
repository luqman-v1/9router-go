### Fixed

- Make jailbreak preset deletion and reordering transactional and chunked, preserve stored metadata, and honor request-cancellation contexts on writes.
- Make model binding listing a pure read that surfaces query errors and omits orphaned bindings without deleting them, and return clear `413` errors for oversize jailbreak request bodies.
