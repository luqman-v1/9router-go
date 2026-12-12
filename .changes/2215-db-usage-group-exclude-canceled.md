### fix(db): do not count canceled requests as usage errors

- The usage group reader now excludes `canceled` from its error sum, matching the daily rollup writer and the sub-day window reader.
- Requests still counts a client abort, so the request total does not move.
- Verified with a four-status regression test plus the existing fold and query parity tests.