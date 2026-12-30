package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"9router/proxy/internal/constants"

	"9router/proxy/internal/atomicfile"
)

// RunLogMaxBytes is the cap the background log is trimmed to at open time.
// Nothing else ever bounds the file: the daemon holds the descriptor for as
// long as it lives and appends to it every request it logs, so without a cap
// one long-lived install fills the data dir with a log nobody will read.
const RunLogMaxBytes int64 = 16 << 20

const logTailMaxBytes int64 = 256 << 10

func openRunLog() (*os.File, error) {
	if err := os.MkdirAll(Dir(), constants.FilePermDir); err != nil {
		return nil, fmt.Errorf("create run dir: %w", err)
	}
	if err := trimIfOversized(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(LogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, constants.FilePermFile)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", LogPath(), err)
	}
	return f, nil
}

func trimIfOversized() error {
	size, err := logSize()
	if err != nil {
		return err
	}
	if size <= RunLogMaxBytes {
		return nil
	}
	if err := moveHeadAside(size - RunLogMaxBytes); err != nil {
		return err
	}

	keep, err := readTail(RunLogMaxBytes)
	if err != nil {
		return err
	}
	// Temp → sync → rename: the log is the only record of what the daemon did,
	// so a crash mid-rewrite must not leave it truncated.
	if err := atomicfile.WriteFile(LogPath(), keep, constants.FilePermFile); err != nil {
		return fmt.Errorf("rewrite trimmed %s: %w", LogPath(), err)
	}
	return nil
}

func readTail(n int64) ([]byte, error) {
	f, err := os.Open(LogPath())
	if err != nil {
		return nil, err
	}
	defer f.Close()

	size, err := logSize()
	if err != nil {
		return nil, err
	}
	offset := max(int64(0), size-n)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	tail := make([]byte, size-offset)
	if _, err := io.ReadFull(f, tail); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return tail, nil
}

func moveHeadAside(headBytes int64) error {
	src, err := os.Open(LogPath())
	if err != nil {
		return fmt.Errorf("open %s for trim: %w", LogPath(), err)
	}
	defer src.Close()

	dstPath := LogPath() + ".1"
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, constants.FilePermFile)
	if err != nil {
		return fmt.Errorf("open %s: %w", dstPath, err)
	}
	defer dst.Close()

	if _, err := io.CopyN(dst, src, headBytes); err != nil {
		return fmt.Errorf("copy trimmed log head to %s: %w", dstPath, err)
	}
	return nil
}

func logSize() (int64, error) {
	fi, err := os.Stat(LogPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	return fi.Size(), nil
}

// LogTail returns the last maxLines lines of the background run log.
//
// Only the tail of the file is read (logTailMaxBytes at most), not the whole
// log, so the cost does not grow with an installation that has been running for
// months. When the last maxLines lines do not fit in that window the seek lands
// mid-line; that fragment is dropped rather than shown as an entry nobody wrote,
// so the caller always gets whole lines.
func LogTail(maxLines int) string {
	data, err := readTail(logTailMaxBytes)
	if err != nil {
		return ""
	}

	// The read window lands mid-line whenever the log is larger than it, so the
	// first fragment is a line nobody wrote in that form. Drop it rather than
	// present it as an entry: everything after the newline is whole.
	if int64(len(data)) == logTailMaxBytes {
		if nl := bytes.IndexByte(data, '\n'); nl >= 0 {
			data = data[nl+1:]
		}
	}

	// A window with no newline at all is one very long line, or an empty log.
	// Splitting it yields a single element either way; the empty case is the one
	// that must not reach the caller as a phantom entry.
	if len(data) == 0 {
		return ""
	}

	lines := strings.Split(strings.TrimRight(string(data), "\r\n"), "\n")
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}
