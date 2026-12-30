//go:build !windows && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package clientconfig

import "os"

func isTerminal(*os.File) bool { return false }

func readPasswordFromConsole(*os.File) ([]byte, error) {
	return nil, ErrNoTTY
}
