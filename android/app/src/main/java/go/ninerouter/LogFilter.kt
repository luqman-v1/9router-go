package go.ninerouter.app
/**
 * Which lines the log screen shows, and how it decides.
 *
 * The filter is a pure decision over [LogReader.LogLine] rather than a
 * property of the view, for two reasons. The screen holds 128 KiB of lines and
 * re-filters on every keystroke, so the rule has to be cheap and it has to be
 * the same rule the operator can read off the screen. And a rule embedded in a
 * fragment needs an activity, a theme and an inflater to be tested, which is
 * how a filter ends up matching on the wrong field and nobody finds out.
 *
 * The level is the gateway's own token: `ERR`, `WRN`, `INF`, `DBG`, and the
 * empty string for a line that carries no level at all. Keeping them as the
 * gateway spells them means an operator who reads `WRN` in a line finds the
 * chip that says the same word.
 */
enum class LogLevel(val token: String) {
    ALL(""),
    ERROR("ERR"),
    WARN("WRN"),
    INFO("INF"),
    DEBUG("DBG"),
    ;

    /**
     * True when [line]'s level belongs in this filter.
     *
     * ALL takes everything, including a line with no level: dropping those
     * would hide the `[config]` and `[autoping]` lines that explain why the
     * gateway is behaving the way it is. Every other filter takes only its own
     * token, so a line with no level is excluded from all of them - it has no
     * level to match, and guessing one would be wrong half the time.
     */
    fun accepts(line: LogReader.LogLine): Boolean =
        this == ALL || line.level == token

    companion object {
        /** The token [LogReader] extracts, or empty when there is none. */
        fun of(line: LogReader.LogLine): LogLevel =
            entries.firstOrNull { it.token == line.level } ?: ALL
    }
}

/**
 * The search box's rule: case-insensitive substring over the whole rendered
 * line.
 *
 * The whole line rather than the message alone, because the level and the
 * bracketed component (`[vault]`, `[autoping]`) are what an operator greps for
 * when they know roughly what happened. Matching is case-insensitive for the
 * same reason: a token like `ERR` and a word typed as `err` are the same
 * question.
 */
object LogSearch {
    /** True when [query] matches [line], with a blank query matching all. */
    fun matches(line: LogReader.LogLine, query: String): Boolean {
        if (query.isBlank()) return true
        val needle = query.trim().lowercase()
        return rendered(line).lowercase().contains(needle)
    }

    /**
     * The line as the screen renders it, level prefix included.
     *
     * Built here rather than taken from the view so the search and the display
     * cannot disagree about what a line looks like: a query that matched the
     * rendering but not the row on screen would be a bug nobody could see.
     */
    fun rendered(line: LogReader.LogLine): String =
        if (line.level.isEmpty()) line.message else "[${line.level}] ${line.message}"
}

/**
 * Applies [level] and [query] to a list of log lines.
 *
 * Both are applied in one pass rather than as two chained filters so a
 * keystroke on a 128 KiB log does one walk, not two. The order of the input is
 * preserved: the screen reads newest-first and reordering here would move a
 * line the operator is looking at.
 */
fun List<LogReader.LogLine>.filterLogs(
    level: LogLevel,
    query: String = "",
): List<LogReader.LogLine> = filter { line ->
    level.accepts(line) && LogSearch.matches(line, query)
}
