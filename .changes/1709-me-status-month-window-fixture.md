### Fixed

- **`/v1/me/status` month window: the test no longer breaks on the first days of a month.** `TestHandleMeStatusPayload` seeded its second usage row at `weekStart-24h` and always expected that row to be counted in `thisMonth`. That holds only while the current week starts on or after the 1st of the month — in the first days of a month the week containing today began in the previous one, so the row fell outside the month window too and the assertion read `usage.thisMonth = ... requests: 1, want 2`. The failure landed on `main`'s `test`, `Race detector` and `Coverage` jobs on 2026-12-01, and the same fixture breaks on 45 days of every year. The row is now placed so that it falls inside exactly one of the week and month windows, and both expectations are computed from the instant that was actually seeded. A new sweep test runs the placement over every day of 2026 and asserts the property the fixture relies on, so the days CI never runs are covered too.

### Verified

- `go test -count=1 ./internal/handlers/chat/` — pass (248.9s).
- `go test -count=1 -run 'TestHandleMeStatusPayload|TestMeStatusSecondRowEveryDayOfTheYear' ./internal/handlers/chat/` — pass, and pass again under `TZ=UTC`, `Etc/GMT-8`, `Etc/GMT-5`, `Etc/GMT+5`, `Asia/Kolkata` and `Pacific/Auckland`.
- The old fixture breaks on 45 of the 365 days of 2026 (1 January to 6 December, plus the 31 December to 1 January rollover); the replacement is consistent on all 365, measured by simulating both placements over the year.
- `go vet ./...` clean, `gofmt -l` clean, no production code touched — the defect was in the test fixture, not in the handler.
