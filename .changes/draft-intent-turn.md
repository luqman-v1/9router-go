Intent routing now reads the turn it is classifying.

## User-visible effect

Still off — a combo with no `intentModel` is routed exactly as before. With one,
the classifier is now handed **this request's own messages** plus the vocabulary it
must answer from, so it classifies what is being asked rather than a description of
it.

## The problem with the first wiring

`applyIntentRouting` called the classifier with `nil` for the turn. That was
wiring in the letter and not in the spirit: the classifier was invoked, which is
what the linter asked for, but it was classifying nothing.

The turn was not available at the point the narrowing ran. It is available one
frame up, at the two call sites that assemble the combo chain — `combo_fallback_chat.go`
and `combo_fallback_messages.go` both hold the request body in scope when they
hand the combo to the strategy — so the narrowing moved there rather than the body
being threaded down through the strategy chain.

## The change

- `applyIntentRouting` takes the body and builds the classifier turn with
  `intentBodyForClassifier`, which carries the messages **and the vocabulary**, so a
  classifier shown the labels cannot answer outside them.
- Both combo call sites narrow before the strategy runs, so the existing strategies
  order what is left rather than choosing from the whole combo. The strategies
  themselves are untouched.

## Tests

All eight from #1933 still pass, plus the degrade paths. The classifier remains a
package variable so those tests drive the decision without an upstream round trip.

## What is still not wired

The upstream transport. `intentClassifier` is a package variable because the
production value has to issue one chat request to the classifier model through the
same auth, connection-selection and error-handling path every other turn takes, and
cutting a shortcut there would bill a turn nobody authorised or send it with the
wrong credential. That transport is the remaining piece and #1933's body says so.
