### feat(routing): latency-weighted pick inside the rotation LRU window

- When round-robin/sticky rotation moves off the sticky window, the next key is now chosen by measured latency: each connection carries a small in-memory EWMA of served-request latency (alpha 0.25, 4096-entry cap, idle entries aged out), and the rotation picks the fastest measured key, ties breaking on least-recently-used order so the choice stays deterministic.
- Fail-open by design: a pool with no latency samples rotates exactly as before (least-recently-used first, never-used rows ahead of stamped ones), so a fresh install or a cold pool sees no behavior change.
- The sticky incumbent is never a weighted candidate, so one fast key cannot collapse the whole rotation onto itself; the sticky window itself is untouched.
- No new dependency, no database read, no timer: the signal is the served latency the forward path already computes, recorded beside the usage row.
- Ported from 9router-pro v0.5.109-pro.19 (opt81) as operator behavior, not upstream parity.