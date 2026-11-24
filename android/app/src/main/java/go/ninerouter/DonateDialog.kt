package go.ninerouter.app

import android.app.Dialog
import android.graphics.Color
import android.graphics.drawable.ColorDrawable
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.widget.LinearLayout
import androidx.fragment.app.DialogFragment

/**
 * The Donate modal: the native counterpart of the dashboard's TopBar Donate
 * modal. Three destinations, stacked as a list rather than a grid — the web
 * ships them full-width for the same reason a two-column grid would leave
 * the third card alone. Each row opens its URL in the browser.
 *
 * The Telegram row points at the redirect page, not an invite link: a
 * rotated or revoked group is then fixed in `site/tg.html` without shipping a
 * new APK to every phone already running one.
 */
class DonateDialog : DialogFragment() {

    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?,
    ): View = inflater.inflate(R.layout.dialog_donate, container, false)

    override fun onCreateDialog(savedInstanceState: Bundle?): Dialog {
        val dialog = super.onCreateDialog(savedInstanceState)
        dialog.window?.let { w ->
            w.setBackgroundDrawable(ColorDrawable(Color.TRANSPARENT))
            w.setLayout(
                (resources.displayMetrics.widthPixels * 0.92).toInt(),
                ViewGroup.LayoutParams.WRAP_CONTENT,
            )
            w.setDimAmount(0.4f)
        }
        return dialog
    }

    override fun onViewCreated(view: View, savedInstanceState: Bundle?) {
        super.onViewCreated(view, savedInstanceState)
        view.findViewById<View>(R.id.donate_close).setOnClickListener { dismiss() }
        view.findViewById<LinearLayout>(R.id.donate_row_repo).setOnClickListener {
            open("https://github.com/luqman-v1/9router-go")
        }
        view.findViewById<LinearLayout>(R.id.donate_row_releases).setOnClickListener {
            open("https://github.com/luqman-v1/9router-go/releases")
        }
        view.findViewById<LinearLayout>(R.id.donate_row_telegram).setOnClickListener {
            open("https://luqman-v1.github.io/9router-go/tg")
        }
    }

    private fun open(url: String) {
        runCatching {
            startActivity(
                android.content.Intent(
                    android.content.Intent.ACTION_VIEW,
                    android.net.Uri.parse(url),
                ),
            )
        }
    }
}
