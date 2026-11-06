package go.ninerouter.app

import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
/**
 * Pins where the gateway's data directory resolves to before the operator has
 * picked one.
 *
 * The rule is that "no saved entry" is not "no directory": the gateway starts
 * against `filesDir/data` on a fresh install and writes its credential files
 * there, so any caller that resolves to null reads an empty token and reports
 * "unauthorized" against a gateway that is running fine. [DataDirStore] owns
 * that answer now, and these tests keep every caller honest about it.
 */
class DataDirResolveTest {
    @get:Rule
    val temp = TemporaryFolder()

    @Test
    fun `the fallback is the app-private data folder`() {
        val dir = DataDirStore.fallbackDir(temp.root)
        assertEquals(File(temp.root, "data"), dir)
    }

    @Test
    fun `the fallback directory is created`() {
        val dir = DataDirStore.fallbackDir(temp.root)
        assertTrue("expected $dir to exist", dir.isDirectory)
    }

    @Test
    fun `the fallback is stable across calls`() {
        // The gateway start path and the CLI token read must agree; if the
        // fallback were not deterministic the two could resolve to different
        // folders and the token would never match.
        assertEquals(
            DataDirStore.fallbackDir(temp.root),
            DataDirStore.fallbackDir(temp.root),
        )
    }
}
