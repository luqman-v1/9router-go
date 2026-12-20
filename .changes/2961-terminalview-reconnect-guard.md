### fix(dashboard): Console Log no longer leaks a live SSE stream per navigation

- The reconnect schedule for the authenticated console-logs SSE transport
  moved into `startSseReconnect` (`web/src/lib/sseReconnect.ts`): a reconnect
  timer that fires after the page unmounts is dropped by an entry guard, and
  the teardown clears the pending timer and aborts the in-flight controller.
  Before, a stream that ended normally scheduled `setTimeout(connect, 5000)`
  untracked, so unmounting inside that window left a zombie authenticated
  stream open until the server timed it out — one per tab switch, stacking.
- Pinned by `web/src/lib/sseReconnect.test.ts` (RED on the pre-fix shape:
  11 fetches after cancel; GREEN: exactly once).
