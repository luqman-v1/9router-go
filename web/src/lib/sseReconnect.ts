// Reconnect loop for an authenticated SSE fetch. Owns the schedule and the
// teardown: a reconnect timer that survives unmount would open a stream
// nobody aborts, so cancel must block both the timer and any in-flight
// connect (issue #2915).
export function startSseReconnect(
  connect: (signal: AbortSignal) => Promise<void>,
  delayMs = 5000
): () => void {
  let cancelled = false
  let controller: AbortController | null = null
  let timer: ReturnType<typeof setTimeout> | null = null

  const run = async () => {
    if (cancelled) return
    try {
      controller = new AbortController()
      await connect(controller.signal)
    } catch {
      // stream closed or aborted — reconnect below
    }
    if (!cancelled) timer = setTimeout(run, delayMs)
  }

  run()

  return () => {
    cancelled = true
    if (timer !== null) clearTimeout(timer)
    controller?.abort()
  }
}
