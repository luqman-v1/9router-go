# Blood port

This package is a Blood port prepared by blood-anything.

Generated with [Blood Anything](https://github.com/lw-xiong/blood-anything) v0.3.0 (Kristanto, A. D., 2026, MIT) — cite it when you use or redistribute this port (CITATION.cff in the blood-anything repo).

1. Read `port_tests.blood` for recorded cases. It is regenerated from state on every gate.
2. Replace each stub in `port.blood` with Blood code. Keep generated function names and signatures.
3. Run `blood-anything gate .` from the project root until it passes.

Add more cases with `blood-anything transfuse . --inputs cases.json --refresh` when a boundary is missing.

Use `blood-anything audit .`, `canary . --strict`, `diff . --summary`, `contract . --check`, `rules .` and `verifier .` to inspect the migration before cutover.
