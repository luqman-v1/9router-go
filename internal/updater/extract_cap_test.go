package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"testing"
)

// elfPayload builds an entry body the scorer accepts as the executable.
func elfPayload(n int) []byte {
	b := make([]byte, n)
	copy(b, []byte("\x7fELF"))
	for i := 4; i < n; i++ {
		b[i] = byte('a' + i%26)
	}
	return b
}

func tarGzEntries(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipEntries(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// An entry above updaterMaxEntryBytes must never be extracted: the checksum
// pins the extracted binary and runs after extraction, so a crafted archive
// inside the download budget would otherwise expand before verification.
func TestExtractExecutableBytesRefusesOversizedEntry(t *testing.T) {
	prev := updaterMaxEntryBytes
	updaterMaxEntryBytes = 1 << 10
	t.Cleanup(func() { updaterMaxEntryBytes = prev })

	payload := elfPayload(4 << 10) // 4KB > the 1KB cap
	for name, data := range map[string][]byte{
		"archive.tar.gz": tarGzEntries(t, "9router-go-linux", payload),
		"archive.zip":    zipEntries(t, "9router-go-linux", payload),
	} {
		got, err := extractExecutableBytes(data, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if bytes.Equal(got, payload) {
			t.Fatalf("%s: oversized entry was extracted (%d bytes)", name, len(got))
		}
	}
}

// A legit release (entry under the cap) still extracts from both containers.
func TestExtractExecutableBytesStillServesNormalEntry(t *testing.T) {
	payload := elfPayload(4 << 10)
	for name, data := range map[string][]byte{
		"archive.tar.gz": tarGzEntries(t, "9router-go-linux", payload),
		"archive.zip":    zipEntries(t, "9router-go-linux", payload),
	} {
		got, err := extractExecutableBytes(data, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("%s: extraction mismatch (%d bytes, want %d)", name, len(got), len(payload))
		}
	}
}
