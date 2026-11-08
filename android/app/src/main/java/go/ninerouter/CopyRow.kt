package go.ninerouter.app
/**
 * One row of the notification's copy-URL menu: a label, the address it copies,
 * and whether that address exists.
 *
 * A value type rather than a view because the decision it carries - what the
 * row renders, and whether it is tappable at all - is what needs testing, and
 * a view needs an activity, a theme and an inflater to say the same thing.
 * The activity binds this to a TextView; the logic stays here.
 *
 * The `usable` flag is the interesting part. Copying a blank string is not an
 * operation, and a row that looks actionable but does nothing is worse than
 * one that visibly is not: an operator who taps a dead row twice concludes
 * the feature is broken rather than that the tunnel is off.
 */
data class CopyRow(
    val label: String,
    val value: String,
    val notRunningLabel: String,
) {
    /** False when there is nothing to copy, which also disables the row. */
    val usable: Boolean get() = value.isNotBlank()

    /**
     * The rendered text: the label above, the address or the reason below.
     *
     * The address appears verbatim, because this is what the operator reads
     * before tapping - and what they will compare against what gets pasted.
     */
    val text: String
        get() = buildString {
            append(label)
            append('\n')
            append(if (usable) value else notRunningLabel)
        }

    companion object {
        /**
         * Builds a row from a resolved address.
         *
         * [labelRes] and [notRunningRes] are string resource ids so the two
         * caller surfaces - the menu and its tests - cannot drift apart in
         * wording. A blank address is the same state as no tunnel at all,
         * which is why there is no separate "off" text: "Not running" is the
         * honest answer for a connector that was never started.
         */
        fun address(
            context: android.content.Context,
            labelRes: Int,
            value: String,
        ): CopyRow = CopyRow(
            label = context.getString(labelRes),
            value = value,
            notRunningLabel = context.getString(R.string.notif_copy_none),
        )
    }
}
