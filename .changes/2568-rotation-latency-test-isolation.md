### test(chat): reset the latency EWMA in the codex plan-order fixture

- The codex plan-order fixture now resets the latency-weighted picker's package-global EWMA samples (and restores them on cleanup), so an earlier test's samples cannot reorder the round-robin sweep it pins.
