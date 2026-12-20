/**
 * A monotonic epoch for one async loader.
 *
 * Two overlapping reads of the same loader — a 5-second poll against a
 * period switch, two quick page clicks — can resolve out of order, and the
 * older response would then overwrite the newer one's results on screen.
 * Take a ticket with `next()` when a read starts and check `isCurrent(ticket)`
 * before every state write: a superseded read's writes are discarded, so the
 * last-initiated read is the one that lands.
 */
export function createStaleGuard() {
  let seq = 0
  return {
    next: () => ++seq,
    isCurrent: (ticket: number) => ticket === seq,
  }
}
