Use errors.Is for the sentinel, as the linter asks.

errorlint rejected `err != ErrMaskingUnavailable` in a test: comparing a sentinel
with `!=` fails on a wrapped error, and the whole point of a sentinel is that a
wrapper cannot disguise it. Changed to `errors.Is`, which is what the lint rule
exists to enforce and what the production caller will do.
