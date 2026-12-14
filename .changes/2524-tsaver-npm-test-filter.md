### TokenSaver / RTK

- npm/jest/pnpm test output is compacted by the jest filter again: the go-test verbatim short-circuit no longer claims a body whose only `FAIL` marker is a jest `FAIL <file>` line (it now requires go's tab-separated `FAIL\t<package>` line or `--- FAIL:`/`panic:`), so failure payloads reach `test-jest.json` and only the failing test list, `Expected:`/`Received:` lines and the `Test Suites`/`Tests` summary survive.
- `pnpm test` and `pnpm run test` name the jest family by command, so the failing suite summary is kept while the `$ jest` banner and PASS echoes are dropped.