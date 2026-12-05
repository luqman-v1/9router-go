### NVIDIA NIM: string-typed tool schema numbers and minimax `thinking`

Ports upstream `decolua@4bdec1c8` (merged).

- **A tool schema whose numeric constraint arrives as a string** (`"maxItems": "12"`) made NIM answer HTTP 200 with a completely empty completion — no content, no tool_calls, no error. `sanitizeNIMBody` now restores those constraints in `body.tools`. `exclusiveMinimum`/`exclusiveMaximum` stay untouched: booleans in draft-04, numbers in draft-06+, and coercing the boolean would make it 0/1.
- **The `thinking` object on a minimax model** is answered with `422 input rejected by content safety screening`; the message blames the content, the cause is the param. It is now dropped for minimax models, scoped to the NVIDIA executor and never used to change routing.

Both properties are pinned by tests that fail on the parent, and a body that needs no coercion is still forwarded byte for byte.
