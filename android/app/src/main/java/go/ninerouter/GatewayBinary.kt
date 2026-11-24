package go.ninerouter.app

import android.content.Context

import java.io.File

/**
 * Resolves the bundled gateway executable.
 *
 * Android 10 (API 29) blocks `exec()` of any file inside the app's home
 * directory: it is a W^X violation, and the failure is `EACCES` at
 * `ProcessBuilder.start()` — after extraction, after `chmod`, with the file
 * present and mode `0750`. That is what this used to do, and it failed with
 * exactly that error on a Redmi 4 running Android 10.
 *
 * The supported location for app-shipped executable code is the native library
 * directory. Shipping the binary as `jniLibs/arm64-v8a/lib9router.so` makes the
 * installer extract it to `/data/app/<pkg>/lib/arm64/`, which the app may
 * execute. [nativeLibraryDir] is where it lands.
 *
 * There is nothing to extract or chmod here: the installer did both.
 */
object GatewayBinary {
    private const val TAG = "GatewayBinary"

    private const val LIB_NAME = "lib9router.so"

    /**
     * Returns the executable gateway file.
     *
     * @throws IllegalStateException when the library is missing or not
     *   executable. Both mean the APK is malformed, and a silent retry would
     *   only turn that into a blank WebView with no explanation.
     */
    fun resolve(context: Context): File {
        val staged = File(File(context.filesDir, "bin"), LIB_NAME)
        if (staged.isFile && staged.canExecute()) {
            AppLog.i(TAG, "gateway library: ${staged.absolutePath} (updated copy, ${staged.length()} bytes)")
            return staged
        }
        return bundled(context)
    }

    /**
     * The copy the installer placed in `nativeLibraryDir`.
     *
     * Also the fallback [resolve] returns, and the one a start path retries with
     * when the writable copy cannot be executed. That cannot be predicted from
     * the file's mode: whether `exec()` is permitted is decided by SELinux for
     * the whole directory, so the only way to find out is to try.
     */
    fun bundled(context: Context): File {
        val dir = context.applicationInfo.nativeLibraryDir
        val file = File(dir, LIB_NAME)

        if (!file.isFile) {
            throw IllegalStateException(
                "gateway library missing from nativeLibraryDir=$dir",
            )
        }
        if (!file.canExecute()) {
            throw IllegalStateException("gateway library is not executable: ${file.absolutePath}")
        }

        AppLog.i(TAG, "gateway library: ${file.absolutePath} (${file.length()} bytes)")
        return file
    }

    /**
     * The Android ABI this install can run, as the release assets are named.
     *
     * `arm64-v8a` → `arm64`, `x86_64` → `amd64`. Read from the first supported
     * ABI the device reports rather than from `Build.SUPPORTED_ABIS[0]` alone,
     * because a device lists the ABIs it can run in preference order and the
     * APK's own primary ABI is the one the installer chose.
     *
     * Returns null for an ABI with no published gateway build: the assets are
     * built by `make cross`, which has no 32-bit ARM target because the gateway
     * needs cgo there. A caller must treat null as "this device cannot take a
     * gateway update" rather than pick a neighbouring architecture.
     */
    fun assetArch(): String? {
        // `Build.SUPPORTED_ABIS` is the ordered list of ABIs this device can
        // run, best first. The first entry with a published gateway build is the
        // one the APK's own library was extracted for, because the installer
        // picks from the same list.
        for (abi in android.os.Build.SUPPORTED_ABIS.orEmpty()) {
            when (abi.lowercase()) {
                "arm64-v8a", "arm64" -> return "arm64"
                "x86_64", "amd64" -> return "amd64"
            }
        }
        return null
    }
}
