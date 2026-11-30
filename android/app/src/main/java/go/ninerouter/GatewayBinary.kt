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
 *
 * ## Why there is no writable copy any more
 *
 * An earlier revision staged a downloaded gateway at `<filesDir>/bin/lib9router.so`
 * and preferred it here, so a newer gateway could arrive without a new APK. That
 * cannot work: the same API 29 rule that made this class necessary applies to
 * that path too, so after one such update the gateway failed to start with
 * EACCES and there was no fallback. The gateway binary now only ever comes from
 * the installer, and a newer gateway arrives as a newer APK through
 * [InAppUpdater] — the path Android actually supports for app-shipped code.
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
}
