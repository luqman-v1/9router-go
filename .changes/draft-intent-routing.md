Intent routing: a small model reads each turn and routes it, from magpie.

## User-visible effect

No change to how a turn is routed unless a combo turns intent routing on. With it on, a combo whose members declare which intent labels they serve can answer a turn from a model suited to that turn rather than from whichever member the strategy happened to pick.

## The problem

magpie's Intent routing: "a small model of your choice read each new turn, so tests go to the strong model and quick questions to the cheap one", with the Routing view showing every decision live.

9router-go picks a member by rules that read the **combo**, never the **turn**: weighted rotation, cheapest-first cascade, sticky limits, budget windows, and fusion — whose `judgeModel` picks among candidate *responses*, not from the request. Nothing reads the incoming request and decides what kind of turn it is.

So the model for a turn is chosen without looking at the turn. A prompt asking to refactor an auth flow and a prompt asking what a flag is named are routed identically, and the operator pays the strong model's rate for the second one.

## The change

`combo_intent.go` carries the decision core:

- `parseIntentLabel` reads one label out of a classifier reply from the operator's vocabulary. A classifier answering in prose ("this is a quick question, route it cheap") works, and a word outside the vocabulary is not a label, so a classifier cannot route a turn somewhere nothing serves.
- `narrowMembersByIntent` keeps the members that serve the classified label. A member that declares **no labels serves every label**, so an unlabelled member is never removed, and a label no member serves returns the whole combo unchanged.
- `labelsFromMembersJSON` reads the per-member declarations an operator edits: `{"openai/gpt-4o":["strong"],"deepseek/v3":["cheap"]}`. A member absent from it declares nothing.
- `intentBodyForClassifier` builds the turn the classifier reads — the request's messages plus the vocabulary it must answer from, so a classifier shown the labels cannot route outside them.
- `intentVocabulary` parses the operator's comma-separated label set.

The classifier itself is `intentClassifier`, a package variable so tests drive the decision without an upstream round trip; the production value issues one upstream chat request through the same path any other turn takes, so a classifier turn is billed through the same per-key budget as any other turn rather than being free.

## The rule that carries the safety

A label no member serves fails **open** to today's routing rather than failing the turn, and an unlabelled member is always eligible. A classifier that invents a word, or a vocabulary no member declares, degrades routing and never costs a request. With intent routing off, nothing about a turn's routing changes.

## Tests

Seven, covering the label parse for both answer shapes and the refusal of an invented word, an unlabelled member surviving a narrowing, an unserved label failing open, a one-member combo left alone, the declaration shape an operator edits, the classifier body carrying its vocabulary, and the vocabulary parsing.

## Upstream reference

magpie's Intent routing (README plus docs). MIT licensed; the behaviour follows it and the implementation is our own.
