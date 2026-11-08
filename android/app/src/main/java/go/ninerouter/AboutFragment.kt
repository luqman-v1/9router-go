package go.ninerouter.app
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.widget.Button
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.getSystemService
import androidx.fragment.app.Fragment
import androidx.lifecycle.lifecycleScope
import kotlinx.coroutines.launch
/**
 * The about screen: what this app is, who built it, and the two version
 * numbers an operator needs when reporting a problem.
 *
 * Split out of Settings for the same reason the tunnels screen was: the two
 * versions are not one number. The gateway's carries the `-exp` marker the
 * update channel filters on, the app's is the package version Android shows,
 * and a bug report that quotes only one of them is missing half the answer.
 * Putting both on their own screen makes them the point rather than the last
 * row of a scroll view.
 *
 * The screen also carries the addresses and the source repository, because
 * they are the three things an operator needs the moment they want to use the
 * gateway from another device or report a problem with it. Each is copyable
 * and shareable: an address that can only be read off a screen is one that
 * gets retyped, and retyping a hostname is where the typos come from.
 */
class AboutFragment : Fragment() {
    /**
     * The public address as the gateway last reported it.
     *
     * Kept rather than re-read on every copy because the share button is a
     * synchronous callback and the API call is not: a copy that fired its own
     * read would either block the click or race it. The value is refreshed
     * whenever [showAccess] runs, which is on every resume.
     */
    private var lastKnownPublicUrl: String = ""
    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?,
    ): View {
        val view = inflater.inflate(R.layout.fragment_about, container, false)
        view.findViewById<TextView>(R.id.about_versions).text = buildString {
            append(getString(R.string.about_gateway_version))
            append(": ")
            append(BuildConfig.GATEWAY_VERSION)
            append("\n")
            append(getString(R.string.about_app_version))
            append(": ")
            append(BuildConfig.VERSION_NAME)
            append(" (")
            append(BuildConfig.VERSION_CODE)
            append(")")
        }
        view.findViewById<Button>(R.id.about_button_copy).setOnClickListener { copyAddress() }
        view.findViewById<Button>(R.id.about_button_share).setOnClickListener { shareAddress() }
        view.findViewById<TextView>(R.id.about_wiki_row).setOnClickListener { openWiki() }
        return view
    }

    /**
     * Fills the address rows once the view exists.
     *
     * showAccess reaches its rows through requireView(), which throws before
     * onCreateView has returned, so the first fill moves here.
     */
    override fun onViewCreated(view: View, savedInstanceState: Bundle?) {
        super.onViewCreated(view, savedInstanceState)
        showAccess()
    }
    override fun onResume() {
        super.onResume()
        // Reread on resume: the tunnel URL arrives asynchronously, so the row
        // is often still empty on the pass that runs while the screen opens.
        showAccess()
    }
    /**
     * Fills the two address rows.
     *
     * The local row is always populated - it is the stored configuration, and
     * it is the one address that is available whether or not the gateway is
     * running. The public row shows the tunnel's address, or says plainly
     * that there is none: a blank row reads as a loading state, and an
     * operator waits for something that is never coming.
     */
    private fun showAccess() {
        val config = GatewayConfig(requireContext())
        requireView().findViewById<TextView>(R.id.about_url_local_value).text = config.dashboardUrl()
        // The public address comes from the gateway's own tunnel API, not from
        // a local cache: the app stopped driving cloudflared, so it stopped
        // being the thing that knows the URL. The read is off the main thread
        // for the same reason every other read of it is.
        val localValue = requireView().findViewById<TextView>(R.id.about_url_public_value)
        localValue.text = getString(R.string.about_url_none)
        viewLifecycleOwner.lifecycleScope.launch {
            val status = TunnelApiClient(requireContext()).status()
            if (view == null) return@launch
            lastKnownPublicUrl = status.address
            localValue.text = status.address.ifBlank { getString(R.string.about_url_none) }
        }
    }
    /**
     * The address worth handing to another device: the public one when a
     * tunnel is up, the local one otherwise.
     *
     * Copying the local address when a tunnel is running would send the
     * operator a URL that only works on the device they are already holding.
     */
    private fun addressToShare(): String =
        lastKnownPublicUrl.ifBlank { GatewayConfig(requireContext()).dashboardUrl() }
    private fun copyAddress() {
        val clipboard = requireContext().getSystemService<ClipboardManager>() ?: return
        clipboard.setPrimaryClip(
            ClipData.newPlainText(getString(R.string.about_share_subject), addressToShare()),
        )
        // Android 13 and above shows its own confirmation when text is copied;
        // a second one from the app would be two toasts for one action. Below
        // that there is no system feedback, so the toast is the only signal
        // that the copy worked.
        if (android.os.Build.VERSION.SDK_INT < android.os.Build.VERSION_CODES.TIRAMISU) {
            Toast.makeText(requireContext(), R.string.about_copied, Toast.LENGTH_SHORT).show()
        }
    }
    private fun shareAddress() {
        val send = Intent(Intent.ACTION_SEND).apply {
            type = "text/plain"
            putExtra(Intent.EXTRA_SUBJECT, getString(R.string.about_share_subject))
            putExtra(Intent.EXTRA_TEXT, addressToShare())
        }
        startActivity(Intent.createChooser(send, getString(R.string.about_share_subject)))
    }
    /**
     * Opens the published documentation in the browser.
     *
     * The wiki used to be its own drawer row backed by its own WebView
     * activity. It was merged into this screen, so the row here opens the same
     * URL the WebView loaded - in the browser, because a second WebView in this
     * app would be a second copy of the loading, error and zoom behaviour that
     * the browser already does, and the docs are a public site with no gateway
     * dependency either way.
     */
    private fun openWiki() {
        startActivity(
            Intent(Intent.ACTION_VIEW, Uri.parse(WIKI_URL)),
        )
    }
    private companion object {
        /** The published docs. Same URL the removed WikiActivity loaded. */
        const val WIKI_URL = "https://luqman-v1.github.io/9router-go/"
    }
}
