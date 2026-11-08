package go.ninerouter.app
import android.app.Notification
import android.content.Intent
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
/**
 * The notification's actions, which are the gateway's whole control surface
 * from outside the app.
 *
 * The count is the contract. SystemUI renders at most three actions and drops
 * the rest silently, so a fourth button is not a warning - it is a control
 * that vanishes on one build and not another. The gateway has three addresses
 * to copy plus Stop, which is four, so the copy action is one button that
 * opens a menu; this test is what keeps a future "just add the tailscale
 * button too" from pushing Stop off the notification.
 *
 * The request codes are pinned for the same reason. Two `PendingIntent`s that
 * differ only in their extras are the same intent to the system - equality is
 * on component, action and request code - so reusing a code makes the second
 * call return the first intent and "Copy URL" stops the gateway.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class NotificationActionTest {
    private fun context() = RuntimeEnvironment.getApplication()
    private fun build(): Notification = GatewayNotification.build(
        context(),
        "Gateway running",
        GatewayNotification.contentIntent(context()),
        GatewayNotification.stopIntent(context()),
    )
    /** The action titles in the order the notification carries them. */
    private fun titles(): List<String> = build().actions?.map { it.title.toString() }.orEmpty()

    /**
     * At most three actions, and Stop is one of them.
     *
     * Three is the count SystemUI renders; anything past it is dropped
     * silently. Stop being rendered is the assertion that matters: it is the
     * action an operator reaches for when something is wrong, and the one an
     * extra button would push off the notification.
     */
    @Test
    fun `notification renders no more than three actions and stop is one`() {
        val rendered = titles()
        assert(rendered.size <= 3) {
            "SystemUI renders at most three notification actions and drops the rest; " +
                "this notification carries ${rendered.size}: $rendered"
        }
        assert(context().getString(R.string.stop) in rendered) {
            "Stop is not rendered among $rendered"
        }
    }

    /**
     * The copy action is one button, not one per address.
     *
     * Three addresses plus Stop is four inline buttons, and the fourth would
     * be dropped by SystemUI with nothing saying which one went missing. One
     * action opening [CopyUrlActivity] is what keeps all four reachable.
     */
    @Test
    fun `the copy action is a single button`() {
        val rendered = titles()
        val copy = context().getString(R.string.notif_copy_url)
        assert(rendered.count { it == copy } == 1) {
            "the copy action should appear once; it appears " +
                "${rendered.count { it == copy }} times in $rendered"
        }
    }

    /**
     * The copy and stop actions open different components.
     *
     * `FLAG_UPDATE_CURRENT` on two intents with the same request code returns
     * the first PendingIntent for both, so the codes have to differ. This
     * compares the intents the shadow actually recorded, which is the only
     * place the collision would be visible.
     */
    @Test
    fun `copy and stop actions are distinct intents`() {
        val copy = GatewayNotification.copyUrlIntent(context())
        val stop = GatewayNotification.stopIntent(context())
        val shadow = shadowOf(context())
        val copyIntent = shadowOf(copy).savedIntent
        val stopIntent = shadowOf(stop).savedIntent
        assert(copyIntent != null && stopIntent != null) {
            "the notification actions did not record their intents"
        }
        assert(copyIntent!!.component != stopIntent!!.component) {
            "copy and stop resolve to the same component (${copyIntent.component}): " +
                "one of the two PendingIntents was deduplicated"
        }
        assert(copyIntent.action != GatewayService.ACTION_STOP) {
            "the copy action carries the stop action"
        }
    }

    /**
     * The copy action opens the menu activity, with a new task.
     *
     * A notification's PendingIntent has no activity to start from, so
     * without FLAG_ACTIVITY_NEW_TASK the start throws and the action
     * silently does nothing - a button that looks wired and is not.
     */
    @Test
    fun `copy action targets the menu activity with a new task`() {
        val intent = shadowOf(GatewayNotification.copyUrlIntent(context())).savedIntent
            ?: error("the copy action did not record its intent")
        assert(intent.component?.className == CopyUrlActivity::class.java.name) {
            "the copy action opens ${intent.component}, not CopyUrlActivity"
        }
        assert(intent.flags and Intent.FLAG_ACTIVITY_NEW_TASK != 0) {
            "the copy intent is missing FLAG_ACTIVITY_NEW_TASK"
        }
    }
}
