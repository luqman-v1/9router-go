//go:build linux

package tray

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func init() {
	socketVerified = verifySocketOwner
}

func verifySocketOwner() bool {
	pid := daemonPID()
	if pid <= 0 {
		return false
	}
	inode, ok := listenerInode(portFromConfig())
	if !ok {
		return false
	}
	holder, ok := pidHoldingSocket(inode)
	if !ok {
		return false
	}
	return holder == pid
}

func listenerInode(port int) (string, bool) {
	want := strings.ToUpper(strconv.FormatInt(int64(port), 16))
	if len(want)%2 == 1 {
		want = "0" + want
	}
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		if inode, ok := scanProcNetTCP(name, want); ok {
			return inode, true
		}
	}
	return "", false
}

func scanProcNetTCP(path, wantPortHex string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	// Read-only file: a close error cannot lose data, and the caller's question
	// ("who owns this socket") is already answered by the bytes read above.
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Scan() // header
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		// sl, local_address, rem_address, st, ..., inode at index 9
		if len(fields) < 10 {
			continue
		}
		if fields[3] != "0A" { // LISTEN
			continue
		}
		addr := fields[1]
		colon := strings.LastIndexByte(addr, ':')
		if colon < 0 || addr[colon+1:] != wantPortHex {
			continue
		}
		return fields[9], true
	}
	return "", false
}

func pidHoldingSocket(inode string) (int, bool) {
	target := "socket:[" + inode + "]"
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return 0, false
	}
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil || pid <= 0 {
			continue
		}
		fdDir := filepath.Join("/proc", d.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue // process exited, or not ours to inspect
		}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if link == target {
				return pid, true
			}
		}
	}
	return 0, false
}
