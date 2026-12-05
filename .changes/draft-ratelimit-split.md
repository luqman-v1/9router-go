Move the rate limiter's two primitives out of the limiter.

## User-visible effect

None. This is a move of declarations between files in one package: every symbol
keeps its name, its package and its behaviour, so no caller, test or wire byte
changes. Verified by the middleware suite, which passes unchanged.

## The problem

`internal/middleware/ratelimit.go` is 1,916 lines and the largest non-generated Go
production file in the tree (#1516). #1516's policy is that `>500 LOC` is a review
signal, not a cut target, and that a split is only worth doing where there is a
real responsibility boundary — so most of the file belongs exactly where it is.

Two pieces do not. The wait queue (`waitQueue`, `waiter`, `newWaiter`) and the
window arithmetic (`slidingWindow`, `windowSpan`, `spansFor`, `longestSpan`) are
primitives underneath the limiter: one holds the callers parked for room, the other
measures how much of a window a key has spent. Neither knows anything about plans,
budgets, keys or the limiter that drives them, and both are used by the limiter
rather than part of it.

With them in place, a file about rate limiting is also a file about the two data
structures underneath it, and reading either means reading both.

## The change

`internal/middleware/ratelimit_window.go` holds the queue and the window
arithmetic, 93 lines. `ratelimit.go` drops to 1,833. The moved code is unchanged —
the diff is a deletion and an identical insertion.

Two notes for the next split in this file: a declaration's doc comment moves with
it, which is why the extraction walks up over the comment rather than starting at
the `type` or `func` line; and the new file needs its own `time` import, which is
the only edit to the moved lines.

## Boundary chosen against #1516's policy

This is a boundary of responsibility, not of size. The rest of `ratelimit.go` —
the limiter itself, its plan and budget sources, its admission and pump paths — is
one concern and stays one file, and the file is still above 500 lines afterwards.
That is the policy's point: the number is a signal to look, not a target to hit.
