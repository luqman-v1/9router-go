### fix(commandcode-goat): stop sending reasoning_effort "none" to the Provider API chat lane

A client that turns thinking off (Claude `thinking: {type: "disabled"}`, or OpenAI `reasoning_effort: "none"`) reached `/provider/v1/chat/completions` with `reasoning_effort: "none"`, and the lane answered `400 Invalid option: expected one of "off"|"low"|"medium"|"high"|"xhigh"|"max"`. On a combo the request failed over; called directly it hard-failed.

Respelling it `"off"` is not enough: a model that cannot turn thinking off refuses that too (`Model "meta/muse-ember-1.1:free" does not support reasoning_effort "off"`), and the live `/provider/v1/models` catalog does not say which models can. `sanitizeCommandcodeGoatChatBody` now drops a `"none"` effort, so the model runs at its default. Every other level passes unchanged, and a body without the field keeps its exact bytes.
