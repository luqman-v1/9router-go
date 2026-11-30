/**
 * Pure decisions behind free-pi's device-flow poll loop, kept out of the
 * Svelte component so they can be unit-tested without a browser.
 *
 * The upstream CLI (dennisonbertram/free-pi-cli src/auth-flow.ts) sleeps
 * `Math.max(interval, retryAfter)` seconds between polls and tolerates up to
 * six consecutive network failures. Reproducing both here matters: honouring
 * retry_after avoids a rate-limit death spiral, and a bounded but generous
 * failure budget stops one flaky request from killing a healthy login.
 */

/** Server-reported `retry_after` is a floor on the poll interval, never a cap. */
export function nextPollDelay(interval: number, retryAfter: number | undefined): number {
  const floor = interval > 0 ? interval : 5
  const hint = typeof retryAfter === 'number' && retryAfter > 0 ? retryAfter : 0
  return Math.max(floor, hint, 1)
}

/**
 * Decide whether a failed poll should stop the loop. 410 (gone) is terminal;
 * other failures are retried until the budget runs out. The CLI uses 6.
 */
export function shouldStopPolling(status: number, failures: number): boolean {
  return status === 410 || failures >= 6
}
