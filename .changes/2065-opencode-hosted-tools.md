### OpenCode free lane drops hosted tool declarations

- A Chat client that declared a server-side tool (`{"type":"web_search"}`) had it forwarded to the free lane. The provider ran the search itself and its own adapter failed the turn mid-stream with `Unsupported Responses output item: web_search_call`.
- The free-lane shaping now removes hosted declarations (the same set the Responses-to-Chat conversion already drops) on every lane, and a hosted `tool_choice` pin relaxes to `"auto"`. The turn completes with the caller's function tools instead of dying on an item the lane cannot carry.
- Function declarations are untouched: the same capability declared as a function comes back as an ordinary `tool_calls` entry the caller executes.
