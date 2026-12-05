### test(agy-acp): stop depending on how many times the pool records a model switch

`TestSelectModelAsksForTheRequestedModel` failed intermittently on CI with

```
session/set_model asked for "gemini-4-hydrogen-medium\ngemini-4-hydrogen-medium",
want "gemini-4-hydrogen-medium"
```

The log held two lines because the pooled turn path legitimately writes that
switch twice: once when the turn creates its own session
(`lease.newSession` → `selectModel`), and once when `release()` refills a
prepared session in the background (`Pool.refill` → `selectModel`). Both target
the same model on the same worker.

The test read the whole file and compared it to a single model id, so it passed
only when the refill goroutine had not yet reached its write. Under CI load that
goroutine sometimes wins the race to the file, and the assertion saw two lines.

The assertion now parses the recorded lines and requires **every** one of them to
name the requested model, failing when none was recorded. That is stricter than
before — the old form compared one concatenated string, so a file containing the
right model plus any second line was the only failure it could express, and it
could not distinguish "wrong model" from "extra line". This one checks each line
individually.

Verified both directions:

- a log containing the requested model twice **passes** (the CI failure),
- a log naming a different model **fails**: with `selectModel` sending
  `gemini-4-hydrogen-high`, the assertion reports
  `asked for "gemini-4-hydrogen-high", want "gemini-4-hydrogen-medium"`.

No production behaviour changed. `internal/acp/agy/pool.go` and `turn.go` are
untouched.

Refs #1516
