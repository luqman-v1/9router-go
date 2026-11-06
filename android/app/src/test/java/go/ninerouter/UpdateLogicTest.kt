package go.ninerouter.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Pins the two pieces of the update path that are pure logic and invisible at
 * runtime: which releases a channel accepts, and which version is newer.
 *
 * Both are easy to get subtly wrong in a way that only shows up when a release
 * actually ships. A string comparison of `1.9.10` vs `1.9.9` says the former is
 * older; a channel filter that forgets the `-exp` marker offers experimental
 * builds to an operator who asked for stable. Neither failure is visible in a
 * screenshot.
 */
class UpdateLogicTest {
    @Test
    fun `stable channel accepts a plain version`() {
        assertTrue(UpdateConfig.accepts(UpdateConfig.CHANNEL_STABLE, "1.9.14"))
    }

    @Test
    fun `stable channel refuses an experimental build`() {
        assertFalse(UpdateConfig.accepts(UpdateConfig.CHANNEL_STABLE, "1.9.15-exp.16"))
    }

    @Test
    fun `experimental channel accepts both`() {
        assertTrue(UpdateConfig.accepts(UpdateConfig.CHANNEL_EXPERIMENTAL, "1.9.14"))
        assertTrue(UpdateConfig.accepts(UpdateConfig.CHANNEL_EXPERIMENTAL, "1.9.15-exp.16"))
    }

    @Test
    fun `a v prefix does not change the channel decision`() {
        assertFalse(UpdateConfig.accepts(UpdateConfig.CHANNEL_STABLE, "v1.9.15-exp.16"))
    }

    @Test
    fun `an unknown channel falls back to stable, not experimental`() {
        // A typo in the stored value must not start offering experimental
        // builds to someone who asked for stable.
        assertFalse(UpdateConfig.accepts("stabel", "1.9.15-exp.16"))
        assertTrue(UpdateConfig.accepts("stabel", "1.9.14"))
    }

    @Test
    fun `numeric compare orders double-digit minors correctly`() {
        // The case a lexicographic compare gets backwards.
        assertTrue(InAppUpdater.isNewer("1.9.10", "1.9.9"))
        assertFalse(InAppUpdater.isNewer("1.9.9", "1.9.10"))
    }

    @Test
    fun `same version is not an update`() {
        assertFalse(InAppUpdater.isNewer("1.9.14", "1.9.14"))
        assertFalse(InAppUpdater.isNewer("1.9.15-exp.16", "1.9.15-exp.16"))
    }

    @Test
    fun `an experimental build is not newer than its stable base`() {
        // The suffix distinguishes builds within a base version; it does not
        // make the base newer.
        assertFalse(InAppUpdater.isNewer("1.9.15-exp.16", "1.9.15"))
    }

    @Test
    fun `a newer base wins regardless of suffix`() {
        assertTrue(InAppUpdater.isNewer("1.10.0-exp.1", "1.9.99"))
    }

    @Test
    fun `a v prefix does not affect the comparison`() {
        assertTrue(InAppUpdater.isNewer("v1.9.15", "1.9.14"))
    }

    @Test
    fun `a shorter version treats missing parts as zero`() {
        assertTrue(InAppUpdater.isNewer("1.9.14.1", "1.9.14"))
        assertFalse(InAppUpdater.isNewer("1.9", "1.9.0"))
    }

    @Test
    fun `the parser finds the android apk asset`() {
        val json = """
            [
              {
                "tag_name": "v1.9.15-exp.17",
                "body": "notes here",
                "assets": [
                  {"name":"9router-go-linux-amd64","browser_download_url":"https://x/linux","size":10},
                  {"name":"9router-go-android-arm64.apk","browser_download_url":"https://x/android","size":67179034}
                ]
              }
            ]
        """.trimIndent()

        val releases = parseReleases(json)
        assertEquals(1, releases.size)
        val release = releases.first()
        assertEquals("v1.9.15-exp.17", release.tagName)
        assertEquals("notes here", release.body)
        assertEquals("https://x/android", release.androidAsset?.url)
        assertEquals(67179034L, release.androidAsset?.size)
    }

    @Test
    fun `a release with no android apk is still parsed, with a null asset`() {
        val json = """
            [
              {
                "tag_name": "v1.9.14",
                "assets": [
                  {"name":"9router-go-linux-amd64","browser_download_url":"https://x/linux","size":10}
                ]
              }
            ]
        """.trimIndent()

        val release = parseReleases(json).first()
        assertEquals("v1.9.14", release.tagName)
        assertNull(release.androidAsset)
    }

    @Test
    fun `an escaped body is unescaped`() {
        val json = """
            [
              {
                "tag_name": "v1.9.14",
                "body": "line one\nline \"two\"",
                "assets": []
              }
            ]
        """.trimIndent()

        val release = parseReleases(json).first()
        assertEquals("line one\nline \"two\"", release.body)
    }

    @Test
    fun `a pretty-printed feed parses the same as a compact one`() {
        // GitHub pretty-prints when the response is large enough, and the first
        // version of this parser returned an empty list for this shape.
        val json = """
            [
              {
                "tag_name": "v1.9.15-exp.17",
                "body": "notes",
                "assets": [
                  {
                    "name": "9router-go-linux-amd64",
                    "browser_download_url": "https://x/linux",
                    "size": 10
                  },
                  {
                    "name": "9router-go-android-arm64.apk",
                    "browser_download_url": "https://x/android",
                    "size": 67179034
                  }
                ]
              }
            ]
        """.trimIndent()

        val release = parseReleases(json).first()
        assertEquals("v1.9.15-exp.17", release.tagName)
        assertEquals("https://x/android", release.androidAsset?.url)
        assertEquals(67179034L, release.androidAsset?.size)
    }

    @Test
    fun `two releases are parsed independently`() {
        // The asset names must contain "android" for the filter to pick them;
        // an earlier version of this test used a.apk and asserted a URL the
        // filter was never going to return.
        val json = """
            [
              {"tag_name":"v1.9.15-exp.17","assets":[{"name":"9router-go-android-arm64.apk","browser_download_url":"u1","size":1}]},
              {"tag_name":"v1.9.14","assets":[{"name":"9router-go-android-arm64.apk","browser_download_url":"u2","size":2}]}
            ]
        """.trimIndent()

        val releases = parseReleases(json)
        assertEquals(2, releases.size)
        assertEquals("u1", releases[0].androidAsset?.url)
        assertEquals("u2", releases[1].androidAsset?.url)
    }

    @Test
    fun `a release whose body contains a quote and a newline is unescaped`() {
        val json = """[{"tag_name":"v1.9.14","body":"say \"hi\"\nthen stop","assets":[]}]"""

        val release = parseReleases(json).first()
        assertEquals("say \"hi\"\nthen stop", release.body)
    }

    @Test
    fun `a non-ascii body survives the round trip`() {
        val json = """[{"tag_name":"v1.9.14","body":"caf\u00e9","assets":[]}]"""

        val release = parseReleases(json).first()
        assertEquals("café", release.body)
    }

    @Test
    fun `a release with no assets array is parsed with a null asset`() {
        val json = """[{"tag_name":"v1.9.14"}]"""

        val release = parseReleases(json).first()
        assertEquals("v1.9.14", release.tagName)
        assertNull(release.androidAsset)
    }

    @Test
    fun `an empty feed parses to nothing`() {
        assertTrue(parseReleases("[]").isEmpty())
    }

    @Test
    fun `a checksums file maps asset names to digests`() {
        val json = """
            [
              {
                "tag_name": "v1.9.14",
                "assets": [
                  {"name":"9router-go-android-arm64.apk","browser_download_url":"https://x/a","size":1}
                ]
              }
            ]
        """.trimIndent()
        val release = parseReleases(json).first()
            .copy(checksumsBody = "abc123  9router-go-linux-amd64\ndef456  *9router-go-android-arm64.apk\n")

        assertEquals("def456", release.sha256For("9router-go-android-arm64.apk"))
        assertEquals("abc123", release.sha256For("9router-go-linux-amd64"))
        assertNull(release.sha256For("not-in-the-file.apk"))
    }

    @Test
    fun `a release with no checksums file yields no digest`() {
        val json = """[{"tag_name":"v1.9.14","assets":[{"name":"a.apk","browser_download_url":"u","size":1}]}]"""
        val release = parseReleases(json).first()
        assertNull(release.sha256For("a.apk"))
    }
}
