### fix(db): match sql.ErrNoRows through wrapping

- All repository no-row comparisons now use one helper that calls `errors.Is`, so a wrapped no-row sentinel still reports "not found".
- Added a regression test for the helper and a request-path combo lookup.
- Verified with the full db suite plus handler, batches, and OAuth suites.