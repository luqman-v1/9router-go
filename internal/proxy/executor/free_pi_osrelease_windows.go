//go:build windows

package executor

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// freePiOSRelease mirrors Node os.release() on Windows: the NT version as
// "major.minor.build" (e.g. 10.0.19045). RtlGetNtVersionNumbers reports the
// true OS version without the compatibility lie of GetVersionEx.
func freePiOSRelease() string {
	major, minor, build := windows.RtlGetNtVersionNumbers()
	if major == 0 && minor == 0 && build == 0 {
		return "10.0.0"
	}
	return fmt.Sprintf("%d.%d.%d", major, minor, build)
}
