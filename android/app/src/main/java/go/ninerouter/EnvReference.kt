package go.ninerouter.app

/**
 * One row of the environment reference shown on the home screen.
 *
 * A row is a variable, not a line: the `.env.example` contract groups its
 * variables under `#` comment headings, and a row carries which group it fell
 * under so the home screen can render the same grouping the file uses instead
 * of one undifferentiated list.
 *
 * @param key the variable name, e.g. `JWT_SECRET`
 * @param value the default the file ships, or "" when the file leaves it
 *   commented out for the operator to fill in
 * @param comment the explanatory text on the line above the variable, or the
 *   trailing comment on its own line; "" when the file says nothing about it
 * @param groupKey the heading the variable was read under, or "" before any
 *   heading was seen
 * @param commentedOut true when the file ships the variable commented out,
 *   which is how `.env.example` marks "set this if you need it"
 */
data class EnvRow(
    val key: String,
    val value: String,
    val comment: String,
    val groupKey: String,
    val commentedOut: Boolean,
)

/**
 * Parses a `.env`-style contract file into [EnvRow]s.
 *
 * Pure and framework-free on purpose: the parser runs in the app, but the
 * rules it applies - what counts as a comment, where a value ends, how a
 * commented-out variable differs from an empty one - are exactly the rules a
 * unit test can pin, and a parser that needs an Android Context to be tested is
 * a parser whose edge cases never get tested.
 *
 * The grammar is the one `docker compose` itself accepts:
 * - `#` starts a comment to end of line
 * - `KEY=VALUE`, where VALUE may be empty
 * - a `# KEY=VALUE` line is a variable the operator may set, not one the
 *   deployment sets; it is reported with [EnvRow.commentedOut] true rather
 *   than dropped, because "this exists and is off" is the answer an operator
 *   is looking for
 * - a `#` comment with no `=` becomes the group heading for the rows that
 *   follow it
 *
 * What it deliberately does not do: expand `${VAR}`, honour quotes as
 * delimiters, or treat `export KEY=VALUE` specially. `.env.example` is a
 * reference document, and the file it describes is read by `docker compose`,
 * not by this parser. A value that needs quoting keeps its quotes in
 * [EnvRow.value], which is what the operator has to paste.
 */
object EnvReference {
    /** Parses [content] into rows, in file order. */
    fun parse(content: String): List<EnvRow> {
        val rows = mutableListOf<EnvRow>()
        var group = ""
        val prose = mutableListOf<String>()
        // Whether the line being read is still inside the comment block that
        // started with a heading. A blank line and an uncommented variable both
        // end a block; a commented-out variable does not, because the file
        // writes whole sections as comments (`# HTTP_PROXY=` under
        // `# Outbound proxy (optional)`) with no blank line between them.
        var inCommentBlock = false
        // `.env.example` in this repo is CRLF: a value or heading that keeps its
        // trailing `\r` is compared against "Server" and never matches, which
        // silently drops the row into the catch-all group and prints a stray
        // control character into the UI. Splitting on \n and trimming the line
        // handles CRLF, LF, and a trailing newline with no final line.
        for (raw in content.split('\n')) {
            val line = raw.trim()
            if (line.isEmpty()) {
                inCommentBlock = false
                prose.clear()
                continue
            }
            if (line.startsWith("#")) {
                val body = line.removePrefix("#").trim()
                val assignment = if (body.contains('=')) splitAssignment(body) else null
                if (assignment != null) {
                    // A commented-out variable: a variable the deployment does
                    // not set but the operator may. Its comment is the prose
                    // directly above it, never the section heading - which is
                    // why `HTTP_PROXY` under `# Outbound proxy (optional)` no
                    // longer carries that heading as though it described the
                    // proxy variable itself.
                    rows += EnvRow(
                        key = assignment.first,
                        value = assignment.second,
                        comment = prose.joinToString(" "),
                        groupKey = group,
                        commentedOut = true,
                    )
                    prose.clear()
                    continue
                }
                if (body.isEmpty()) continue
                if (!inCommentBlock) {
                    // The first comment line of a block names the section the
                    // rows below it belong to.
                    group = body
                    prose.clear()
                    inCommentBlock = true
                } else {
                    // A later line of the same block is prose about the
                    // variable it sits above.
                    prose += body
                }
                continue
            }
            val assignment = splitAssignment(line) ?: continue
            rows += EnvRow(
                key = assignment.first,
                value = assignment.second,
                comment = prose.joinToString(" "),
                groupKey = group,
                commentedOut = false,
            )
            prose.clear()
            inCommentBlock = false
        }
        return rows
    }

    /**
     * Splits `KEY=VALUE` at the first `=`.
     *
     * Returns null for a line that is not an assignment, so the caller can skip
     * it with `?: continue` rather than parsing twice. The first `=` wins
     * because a value may legitimately contain one (a base64 secret, a URL
     * query string).
     */
    private fun splitAssignment(line: String): Pair<String, String>? {
        val eq = line.indexOf('=')
        if (eq <= 0) return null
        val key = line.substring(0, eq).trim()
        if (key.isEmpty()) return null
        return key to line.substring(eq + 1).trim()
    }

    /**
     * The label a group heading is shown under.
     *
     * The heading text in `.env.example` is prose ("# Required", "# Server"),
     * and showing that prose verbatim in a list of variables would read as a
     * sentence fragment. The mapping below is by heading, so a heading that is
     * renamed upstream falls to [R.string.env_group_other] rather than showing
     * a stale label - and an operator still sees the row, which is the part
     * that matters.
     */
    fun groupLabelRes(groupKey: String): Int = when (groupKey) {
        "Required" -> R.string.env_group_required
        "Server" -> R.string.env_group_server
        "OAuth client credentials" -> R.string.env_group_oauth
        // The file writes the heading as "Outbound proxy (optional)"; the
        // "(optional)" is about the section, not about any variable in it, so
        // the label drops it rather than rendering it twice.
        "Outbound proxy (optional)" -> R.string.env_group_proxy
        "Routing" -> R.string.env_group_routing
        else -> R.string.env_group_other
    }
}
