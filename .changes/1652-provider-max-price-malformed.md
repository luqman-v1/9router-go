### Fixed

- `provider.max_price`: a malformed axis no longer arms a zero price
  ceiling. A string or out-of-range axis (e.g. `{"prompt":"x"}`,
  `{"prompt":1e400}`) used to decode to `prompt<=0` and refuse every priced
  candidate; the malformed ceiling is now dropped and the request proceeds
  uncapped.
- A malformed `max_price` no longer drops the steering fields written after
  it: `only`/`order`/`ignore` in the same `provider` object still apply.
- The `max_price` changelog fragment is renamed to its PR number (#1606) and
  its "malformed leaves the whole steer inert" sentence is corrected to the
  behaviour above.
