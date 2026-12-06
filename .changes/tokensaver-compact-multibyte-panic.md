### Fixed

- Check rune count instead of byte length before slicing head and tail previews in `formatCompactedSummary` to prevent slice-bounds panics and overlapping summaries on multibyte UTF-8 tool outputs.
