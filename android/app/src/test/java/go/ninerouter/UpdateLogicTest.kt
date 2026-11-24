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
    fun `a later experimental build is newer than an earlier one on the same base`() {
        // The regression this pins: the suffix used to be stripped before
        // comparing, so every -exp.N on one base compared equal and an operator
        // on the experimental channel was told they were up to date forever.
        assertTrue(InAppUpdater.isNewer("1.9.16-exp.13", "1.9.16-exp.2"))
        assertFalse(InAppUpdater.isNewer("1.9.16-exp.2", "1.9.16-exp.13"))
        assertTrue(InAppUpdater.isNewer("1.9.17-exp.9", "1.9.17-exp.10").not())
        assertTrue(InAppUpdater.isNewer("1.9.17-exp.10", "1.9.17-exp.9"))
    }

    @Test
    fun `experimental numbering compares numerically, not as text`() {
        // "exp.9" > "exp.13" as a string, which is the wrong answer.
        assertTrue(InAppUpdater.compare("1.9.17-exp.13", "1.9.17-exp.9") > 0)
        assertTrue(InAppUpdater.compare("1.9.17-exp.9", "1.9.17-exp.13") < 0)
    }

    @Test
    fun `the stable build of a base outranks its experimental builds`() {
        assertTrue(InAppUpdater.isNewer("1.9.15", "1.9.15-exp.16"))
        assertFalse(InAppUpdater.isNewer("1.9.15-exp.16", "1.9.15"))
    }

    @Test
    fun `a gateway binary asset is matched by name and ABI`() {
        val json = """
            [
              {
                "tag_name": "v1.9.17-exp.13",
                "assets": [
                  {"name":"9router-go-linux-amd64","browser_download_url":"https://x/linux","size":10},
                  {"name":"9router-go-android-arm64","browser_download_url":"https://x/arm64","size":44},
                  {"name":"9router-go-android-arm64.apk","browser_download_url":"https://x/apk","size":67}
                ]
              }
            ]
        """.trimIndent()

        val release = parseReleases(json).first()
        assertEquals("https://x/arm64", release.gatewayBinaryAsset("arm64")?.url)
        assertEquals(44L, release.gatewayBinaryAsset("arm64")?.size)
        // The APK shares the stem and must never be resolved as the binary.
        assertNull(release.gatewayBinaryAsset("amd64"))
        assertEquals("https://x/arm64", release.gatewayBinaryAsset()?.url)
    }

    @Test
    fun `a release with only desktop assets has no gateway binary`() {
        val json = """
            [
              {
                "tag_name": "v1.9.17",
                "assets": [
                  {"name":"9router-go-linux-amd64","browser_download_url":"https://x/linux","size":10}
                ]
              }
            ]
        """.trimIndent()

        val release = parseReleases(json).first()
        assertNull(release.gatewayBinaryAsset("arm64"))
        assertNull(release.gatewayBinaryAsset())
    }

    // ---- gateway-binary-only update path ----
    //
    // These cover the failure the whole change exists for: the in-place updater
    // used to require a release that carried an APK, so a release shipping only
    // `9router-go-android-arm64` was never offered.

    /** Shorthand for a release carrying exactly [assets]. */
    private fun release(tag: String, vararg assets: String) = Release(
        tagName = tag,
        body = null,
        androidAsset = null,
        assets = assets.map { Release.Asset(it, "https://x/$it", 1) },
    )

    private fun ordered(vararg releases: Release, channel: String) =
        GatewayBinaryUpdater.orderedOnChannel(releases.toList(), channel)

    @Test
    fun `a release carrying only a gateway binary is a valid update`() {
        val chosen = GatewayBinaryUpdater.selectGatewayRelease(
            ordered(release("v1.9.17-exp.13", "9router-go-android-arm64"), channel = "experimental"),
            "arm64",
        )
        assertEquals("v1.9.17-exp.13", chosen?.first?.tagName)
        assertEquals("https://x/9router-go-android-arm64", chosen?.second?.url)
    }

    @Test
    fun `ordering puts a later experimental build first`() {
        val tags = ordered(
            release("v1.9.16-exp.2", "9router-go-android-arm64"),
            release("v1.9.16-exp.13", "9router-go-android-arm64"),
            release("v1.9.16-exp.9", "9router-go-android-arm64"),
            channel = "experimental",
        ).map { it.tagName }

        assertEquals(listOf("v1.9.16-exp.13", "v1.9.16-exp.9", "v1.9.16-exp.2"), tags)
    }

    @Test
    fun `a newer tag without the binary does not hide an older one that has it`() {
        val chosen = GatewayBinaryUpdater.selectGatewayRelease(
            ordered(
                release("v1.9.18", "9router-go-linux-amd64"),
                release("v1.9.17", "9router-go-android-arm64"),
                channel = "stable",
            ),
            "arm64",
        )
        assertEquals("v1.9.17", chosen?.first?.tagName)
    }

    @Test
    fun `a channel whose every release lacks the binary yields nothing`() {
        assertNull(
            GatewayBinaryUpdater.selectGatewayRelease(
                ordered(
                    release("v1.9.17", "9router-go-linux-amd64"),
                    release("v1.9.16", "9router-go-darwin-arm64"),
                    channel = "stable",
                ),
                "arm64",
            ),
        )
    }

    @Test
    fun `a device with no published ABI yields nothing rather than another arch`() {
        // 32-bit ARM has no gateway build: `make cross` needs cgo for it.
        assertNull(
            GatewayBinaryUpdater.selectGatewayRelease(
                ordered(release("v1.9.17", "9router-go-android-arm64"), channel = "stable"),
                "armv7",
            ),
        )
    }

    @Test
    fun `a stable install is not offered an experimental binary`() {
        val stable = ordered(
            release("v1.9.17-exp.13", "9router-go-android-arm64"),
            release("v1.9.14", "9router-go-android-arm64"),
            channel = "stable",
        )
        assertEquals("v1.9.14", stable.first().tagName)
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
