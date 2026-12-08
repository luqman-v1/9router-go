### OpenCode hosted web results reach the model as text

- A `tool` message carrying the result in `content` failed the lane's Responses validation (`input/N/output: must be string; must be array; ...`). Moving the result to `output` passed validation but the lane's chat adapter dropped the body: the model saw `[]` and answered "no results" while the search lane had returned real hits.
- Probe matrix against the live lane: `content` only → 400; `content` + `output` → 400; `output` only, `output` + `name`, and an array `output` → 200, but the model receives an empty result in every accepted shape.
- The hosted web loop now appends the executed search/fetch output as an ordinary user turn that ends with "answer using these results, citing source URLs", and drops the assistant tool-call turn. The model answers from the real hits instead of an empty tool slot.
- Calls named `websearch`/`webfetch` (the lane's own builtin spelling) run through the same lanes as `web_search`/`web_fetch`.
- The turn stays capped at two executed rounds; after that the closing answer is served and a leftover tool call is stripped rather than ending with an empty message.
