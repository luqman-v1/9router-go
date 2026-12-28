//go:build !windows && !linux && !darwin

package executor

// freePiOSRelease on GOOS values without a Node-equivalent release source in
// this build. The pi User-Agent token is best-effort there; the platform and
// arch tokens still identify the client shape upstream gates on.
func freePiOSRelease() string {
	return "0.0.0"
}
