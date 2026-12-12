### fix(semanticcache): include top_p and stop in the cache key

- The semantic cache key now folds `top_p` and `stop`, so requests that differ only in sampling parameters no longer share a cached body.
- Added a regression test for scalar, zero, string, and stop-list spellings.
- Verified with the semanticcache suite, vet, gofmt, and diff checks.