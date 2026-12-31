package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"testing"
)

func TestExtractExecutableBytes_RejectsOversizedTarEntry(t *testing.T) {
	origLimit := maxExtractedEntryBytes
	maxExtractedEntryBytes = 64 * 1024 // 64 KiB cap for fast test
	t.Cleanup(func() { maxExtractedEntryBytes = origLimit })

	// Build a valid .tar.gz with an entry claiming 1 MiB of zeros (far above cap).
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	const oversized = 1 << 20
	if err := tw.WriteHeader(&tar.Header{
		Name:     "9router-go",
		Mode:     0o755,
		Size:     oversized,
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write(make([]byte, oversized)); err != nil {
		t.Fatalf("write tar payload: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}

	_, err := extractExecutableBytes(buf.Bytes(), "9router-go_linux_amd64.tar.gz")
	if !errors.Is(err, errArchiveEntryTooLarge) {
		t.Fatalf("extractExecutableBytes() err = %v, want %v", err, errArchiveEntryTooLarge)
	}
}

func TestExtractExecutableBytes_RejectsOversizedZipEntry(t *testing.T) {
	origLimit := maxExtractedEntryBytes
	maxExtractedEntryBytes = 64 * 1024
	t.Cleanup(func() { maxExtractedEntryBytes = origLimit })

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("9router-go.exe")
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	if _, err := w.Write(make([]byte, 1<<20)); err != nil {
		t.Fatalf("write zip payload: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	_, err = extractExecutableBytes(buf.Bytes(), "9router-go_windows_amd64.zip")
	if !errors.Is(err, errArchiveEntryTooLarge) {
		t.Fatalf("extractExecutableBytes() err = %v, want %v", err, errArchiveEntryTooLarge)
	}
}

func TestReadBoundedArchiveEntry_RejectsLyingHeaderStream(t *testing.T) {
	// Even if a header lies about size, readBoundedArchiveEntry enforces the cap.
	payload := bytes.Repeat([]byte("a"), 2048)
	_, err := readBoundedArchiveEntry(bytes.NewReader(payload), 1024)
	if !errors.Is(err, errArchiveEntryTooLarge) {
		t.Fatalf("readBoundedArchiveEntry() err = %v, want %v", err, errArchiveEntryTooLarge)
	}
	got, err := readBoundedArchiveEntry(bytes.NewReader(payload[:1024]), 1024)
	if err != nil {
		t.Fatalf("readBoundedArchiveEntry(exact limit) unexpected err = %v", err)
	}
	if len(got) != 1024 {
		t.Fatalf("len(got) = %d, want 1024", len(got))
	}
}
