### perf(tokensaver): skip the RTK decode when the body carries no tool output

`CompressMessagesWithConfig` runs on every request (`RTKEnabled` defaults
to true) and on every combo fallback attempt, and it decoded the body twice
plus built the tool-call map before concluding a tool-free turn had nothing
to compress.

- A two-literal gate (`tool`, `function_call_output`) returns the caller's
  exact bytes with `changed=false` when neither literal and no backslash
  byte is present — the result the walk already returned for those bodies.
  A backslash byte keeps JSON `\uXXXX` escape spellings on the walk path.
- Every compressible shape (OpenAI `role:"tool"`, Claude `tool_result`,
  Responses `function_call_output`) is pinned by a fixture that gates true
  and still compresses end to end.

Measured (Legion5, go1.27.4, `-benchmem -count=5`): plain 460 B chat body
~11.9 µs / 2666 B / 38 allocs → ~0.57 µs / 0 B / 0 allocs; the tool-body
walk path is unchanged (~73 µs, +0.5 µs gate).
