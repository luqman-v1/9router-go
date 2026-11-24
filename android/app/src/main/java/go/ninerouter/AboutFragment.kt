package go.ninerouter.app
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.widget.TextView
import androidx.fragment.app.Fragment
import androidx.lifecycle.lifecycleScope
import kotlinx.coroutines.launch
/**
 * The about screen: what this app is, and the two version numbers an operator
 * needs when reporting a problem.
 *
 * Split out of Settings for the same reason the tunnels screen was: the two
 * versions are not one number. The gateway's carries the `-exp` marker the
 * update channel filters on, the app's is the package version Android shows,
 * and a bug report that quotes only one of them is missing half the answer.
 *
 * The screen also carries the addresses and the source repository, because
 * they are the three things an operator needs the moment they want to use the
 * gateway from another device or report a problem with it. Each is selectable
 * (long-press to copy), which is what the design system does for every
 * address row.
 */
class AboutFragment : Fragment() {

    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?,
    ): View {
        val view = inflater.inflate(R.layout.fragment_about, container, false)
        view.findViewById<TextView>(R.id.about_app_version).text =
            "${BuildConfig.VERSION_NAME} (${BuildConfig.VERSION_CODE})"
        view.findViewById<TextView>(R.id.about_gateway_version).text = BuildConfig.GATEWAY_VERSION
        // The docs row opens the published documentation in the browser.
        view.findViewById<TextView>(R.id.about_url_docs).setOnClickListener {
            startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(WIKI_URL)))
        }
        // The repo row opens the GitHub repository in the browser.
        view.findViewById<TextView>(R.id.about_url_repo).setOnClickListener {
            startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(REPO_URL)))
        }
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
     * Fills the local address row.
     *
     * The local row is always populated - it is the stored configuration, and
     * it is the one address that is available whether or not the gateway is
     * running. The public/tunnel address is not shown here: Home's
     * Publishing & Tunnels section is the single place that surfaces it.
     */
    private fun showAccess() {
        val config = GatewayConfig(requireContext())
        requireView().findViewById<TextView>(R.id.about_url_local).text = config.dashboardUrl()
    }

    private companion object {
        /** The published docs. Same URL the removed WikiActivity loaded. */
        const val WIKI_URL = "https://luqman-v1.github.io/9router-go/"
        /** The source repository. Same repo that builds both the app and the gateway. */
        const val REPO_URL = "https://github.com/luqman-v1/9router-go"
    }
}
