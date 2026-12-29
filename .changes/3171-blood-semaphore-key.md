### chore: add verified Blood port of resilience.SemaphoreKey

- Add the Blood port package (`blood/`) and its recorded verification state (`.blood-anything/state.json`) for `SemaphoreKey`, produced with [Blood Anything](https://github.com/lw-xiong/blood-anything) v0.3.0 (`bleed` mode). Cite Blood Anything when reusing this port: Kristanto, Alexander Davin (2026), *Blood Anything* v0.3.0, MIT, https://github.com/lw-xiong/blood-anything (see its CITATION.cff).
- 24 recorded cases and 8 held-out cases pass the behavioral gate against the Go implementation (blood 0.0.25): `gate passed: 1 units, 24 cases match recorded and held-out behavior (seed 0)`.
- Measured with the bench protocol (full process time, median of 50 runs): Go 2.72 ms → Blood 0.63 ms (~4.3x faster); 2M-call loop 37.3 ns → 35.7 ns per call (parity — the win is process startup).
- Run `blood-anything gate .` from the repo root to re-verify; no Go code or runtime behavior changes.
