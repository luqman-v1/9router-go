### Fixed

- **chat**: The delayed hedge's recursion now shares the turn's visited-combo set instead of walking a clone taken before the turn marked its own combos. A hedged member that also failed no longer dispatches the same fallback combo the turn is dispatching, which paid for the same upstream request twice per answer; a raced sibling can no longer slip a second dispatch between the visited check and the dispatch.
