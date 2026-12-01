### Fixed

- `TestHandleMeStatusPayload` (`internal/handlers/chat/me_status_test.go`) no
  longer fails on a calendar boundary. It seeds a second usage row a day before
  the current week starts — which is what makes it a *week*-window miss — and
  then asserted that the *month* window holds both rows. That only holds when
  the month began more than a day before the week did: on the first days of a
  month the week starts in the previous month, so the row is outside the month
  window too and the assertion expected `2` where the handler correctly returns
  `1`.

  The expected count is now derived from the same dates the test seeds
  (`!beforeWeek.Before(monthStart)`), so the assertion describes the behaviour
  instead of the day the suite happens to run on. Reproduced on 2026-12-01
  (`month start 2026-12-01`, `thisMonth.requests = 1`), which failed on `main`
  and took the `test`, `Coverage` and `Race detector` jobs with it.
