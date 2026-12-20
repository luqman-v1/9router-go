### Fixed
- Freebuff chat requests recover from a stale session again: 428 `waiting_room_required`, 409 `session_superseded` and 410 `session_expired` arrive from the shared request sender as errors, not responses, so the drop-lease → clear-session → re-claim → one-retry recovery block was unreachable and every stale seat surfaced as an opaque upstream failure.
- Model-locked and country-block structuring on the stale statuses, the limited-IP passthrough, and the single retry all run off the unwrapped error body; other non-200 statuses keep the previous wrapped-error path.
- Verified with a focused test driving a 409 `session_superseded` then a completion from a fake upstream and asserting the re-claim, the retry and the cached session.
