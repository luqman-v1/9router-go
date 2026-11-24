package go.ninerouter.app

/**
 * The one gateway process this app runs.
 *
 * This used to be a map keyed by instance id, because the app could run several
 * gateways at once for sale. Personal use runs one, so the state is one process
 * and one start time — and the service still reads it through this object, so
 * the launch, stop and status paths cannot disagree about what is running.
 *
 * The value is the child process itself rather than a wrapper record:
 * `Process.isAlive` is already the authoritative answer to "is the gateway up",
 * and a second flag would be one more thing to keep in step with it.
 */
object InstanceRegistry {

    @Volatile
    private var child: Process? = null

    /**
     * When the child was launched, in `elapsedRealtime` terms; zero when it is
     * not running.
     *
     * `elapsedRealtime` rather than `currentTimeMillis`: it is monotonic, so a
     * clock adjustment cannot make the uptime go backwards, and a screen that
     * reads it after a rotation keeps counting from the service's start rather
     * than from its own.
     */
    @Volatile
    private var launchedAt: Long = 0L

    /** The live child, or null when the gateway is not running. */
    val process: Process?
        get() = child?.takeIf { it.isAlive }

    val isRunning: Boolean
        get() = process != null

    /** Records a freshly started child, replacing any dead one. */
    fun put(started: Process) {
        child = started
        launchedAt = android.os.SystemClock.elapsedRealtime()
    }

    /** Drops the claim. Safe to call when nothing is running. */
    fun remove() {
        child = null
        launchedAt = 0L
    }

    /** The uptime in `elapsedRealtime` terms, or 0 when it is not running. */
    val startedAt: Long
        get() = if (isRunning) launchedAt else 0L
}
