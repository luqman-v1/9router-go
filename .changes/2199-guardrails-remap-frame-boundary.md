### fix(guardrails): keep a streamed redaction in one delta

- `remap` treated a frame boundary as a change start and emitted the replacement for both adjacent frames, so the joined stream carried the placeholder twice.
- A replacement now belongs to the first frame that crosses the change start, with the last frame owning an insertion at the stream end.
- Verified with a table-driven test covering boundary-aligned frames, an empty first frame, a zero-length middle span, and insertion after the last frame.