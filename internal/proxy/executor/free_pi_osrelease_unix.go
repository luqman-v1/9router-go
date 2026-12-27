//go:build !windows && (linux || darwin)

package executor

import "golang.org/x/sys/unix"

// freePiOSRelease mirrors Node os.release() on Linux/macOS: the kernel
// release string from uname(2) (e.g. 6.8.0-45-generic, 24.6.0).
func freePiOSRelease() string {
	var uts unix.Utsname
	if err := unix.Uname(&uts); err != nil {
		return "0.0.0"
	}
	return unix.ByteSliceToString(uts.Release[:])
}
