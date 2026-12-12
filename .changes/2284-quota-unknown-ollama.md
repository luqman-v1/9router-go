### fix(quota): classify unreported Ollama Cloud limits as unknown and exclude from bulk enable

- Ollama Cloud responses with no `quotas` now parse to one `unknown`-status row instead of an empty provider block.
- Quota rows get an explicit `quotaStatus` classification: available, depleted, or unknown for missing/infinite totals.
- Bulk “Enable available” skips unknown-limit connections, and expiring-first sorting places unknown-limit connections after known ones.