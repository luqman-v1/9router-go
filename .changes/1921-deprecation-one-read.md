The deprecation clear path reads the badge once instead of twice.

## User-visible effect

No user-visible change. Every verdict the path could reach is unchanged: nothing
recorded clears nothing, a live badge is dropped, and a cooldown badge whose
window is still open is left alone.

## The problem

Two reads of the same row happened back to back on the clear path.
`ChatHandler.clearModelDeprecation` reads the deprecation record — to decide
whether there is a badge to retract at all, and to log what it was — and then
hands the provider and model to `Repo.ClearModelDeprecation`, which read the
same row again to make the cooldown decision and delete it.

The row is a single kv value, and the read is the expensive half. A caller
holding the record should not pay for a second read of what it already has.

## The change

`Repo.ClearModelDeprecationFiling(provider, model, dep)` takes the record the
caller already read and makes the cooldown decision and the delete from it.
`ClearModelDeprecation` keeps its own read and delegates, so the bulk caller in
`RetainLiveModels` — which has no record in hand — is untouched. A nil record is
the verdict a read that found nothing reached, and it clears nothing.

## Tests

- `TestClearModelDeprecationKeepsEveryVerdict` — the three verdicts, end to end
  against a real database: no record, a live badge, and a live-window cooldown.
- `TestClearModelDeprecationFilingMatchesTheReadingPath` — the equivalence the
  refactor rests on: handed the same record, the filing method reaches the same
  delete-or-keep verdict as the reading method, including the nil case.
- `TestClearModelDeprecationHandlerLogsWhatItCleared` — the handler keeps its own
  contract: it returns before filing when there is no badge, and clears the badge
  it read.

The cooldown test constructs a window that is still open, because a lapsed
cooldown reads as unknown and is cleared by design — that distinction is the
reason this path reads at all before it deletes.
