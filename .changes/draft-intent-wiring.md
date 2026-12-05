Intent routing is wired: the classifier is called, and a combo's members narrow.

## User-visible effect

Still off — a combo with no `intentModel` configured is routed exactly as before,
byte for byte. With one configured, a combo whose members declare which intent
labels they serve can answer a turn from a model suited to that turn.

## The problem with the first cut

golangci-lint rejected #1933's first commit: `var intentClassifier is unused`. It
was right. I had shipped the decision core with the classifier declared but never
called, which is a feature that cannot run and a lint finding that said so. The
honest fix was to wire it, not to delete the variable.

## The change

- `applyIntentRouting` runs on the combo path before the strategy orders the
  members, so the existing strategies choose among what is left. It reads the
  combo's intent config, asks the classifier, and narrows.
- `intentConfigFor` reads the same settings row every other combo setting does, so
  an operator configures intent routing beside the strategy they already set.
- `db.ComboStrategy` gains `intentModel`, `intentVocabulary` and `intentMembers`.
  They are settings fields in the existing JSON column — no schema change.

Four ways the feature declines to act, each one today's routing rather than an
error: no classifier wired, a combo with no intent block, a classifier call that
fails, and a classifier that answers outside the vocabulary. `TestApplyIntentRoutingDegradesEveryWayItCan`
pins all four, which is the test that makes an optional feature safe to add.

## What is still not wired

The upstream call the classifier makes. `intentClassifier` is a package variable so
tests drive it, and `applyIntentRouting` passes it no body yet — the turn it reads
is not assembled at this point in the resolution path. That is the next piece, and
#1933's body says so rather than letting a reader assume the feature is finished.
