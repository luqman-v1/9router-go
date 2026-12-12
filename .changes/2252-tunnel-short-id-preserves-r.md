### fix(tunnel): preserve valid r-prefixed short IDs

- `ResolveShortID` no longer trims `router`, `redfox`, and `r2d2` into unrelated ids.
- A valid id is returned verbatim; only an invalid `r`-prefixed value has one leading `r` removed and is re-validated.
- Updated the pinned doubled-prefix test to the stated trade-off.