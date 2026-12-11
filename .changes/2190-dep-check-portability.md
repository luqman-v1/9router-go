### chore(agents): a compile-free portability pre-flight for dependency changes

Changing a dependency no longer requires a cross-compile locally. The
portability gate now has two levels, and the cheap one is the local step.

**`make dep-check` — the local step.** It resolves every package of the module
against every `CROSS_TARGETS` pair with `CGO_ENABLED=0`, using `go list`, so
nothing is compiled. A package with no files for that target fails the check
with "build constraints exclude all Go files". That covers both breakages a
dependency can introduce:

- a package that ships files for only some platforms (`x_linux.go` only);
- a package that needs cgo and has no `!cgo` stub — with cgo off, a cgo-only
  package has no files for the target at all.

A cgo package that *does* have a `!cgo` stub is portable by design and is
correctly not reported. The package list is built with `CGO_ENABLED=1` on
purpose: with cgo disabled, `go list` itself drops a cgo-only package from the
list, and the check would never look at it.

**Measured on the reference dev box (4 vCPU, 11 GB RAM, go1.27.5), cold build
cache:** `make dep-check` took **8.9s**; `make cross-check` took **20m34s**
(1234s). The difference is that `cross-check` recompiles the 692-package
dependency closure once per target, because Go's build cache is keyed per
target.

**What `dep-check` cannot see:** a type error, or an API that no longer
matches. Those need a real compile, so `make cross-check` stays where it is —
CI's `cross` job, on every PR. The two levels together give the same
guarantee as the old single local loop; only the location of the minutes
changed.

Verified by injecting each failure shape into the tree: a linux-only package
and a cgo-only package are both caught by `make dep-check` (exit 1), and a
cgo package with a `!cgo` stub correctly passes.

AGENTS.md §4.F now names the two levels, §4.I's dependency exception points
at `dep-check`, §7's verify block and §9.E's dependency checklist use it, and
the `docs/` playbooks were updated to match.
