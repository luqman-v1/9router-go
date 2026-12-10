package tunnel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestDownloadAndExtract_ExtractsValidBinaryFromTGZ(t *testing.T) {
	isolateDataDir(t)
	if err := os.MkdirAll(binDir(), 0o755); err != nil {
		t.Fatalf("mkdir binDir: %v", err)
	}

	payload := append(append([]byte{}, magicFor()[0]...), make([]byte, minBinarySize)...)
	var archive bytes.Buffer
	// NoCompression keeps the archive >= minBinarySize so fetchToFile's size floor passes.
	gw, err := gzip.NewWriterLevel(&archive, gzip.NoCompression)
	if err != nil {
		t.Fatalf("gzip writer: %v", err)
	}
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Name:     binBaseName,
		Typeflag: tar.TypeReg,
		Mode:     0o755,
		Size:     int64(len(payload)),
	}); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	tgzBytes := archive.Bytes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(tgzBytes)
	}))
	defer srv.Close()

	dest, err := downloadAndExtract(context.Background(), srv.URL+"/cloudflared.tgz")
	if err != nil {
		t.Fatalf("downloadAndExtract failed: %v", err)
	}
	if dest != BinPath() {
		t.Fatalf("dest = %q, want %q", dest, BinPath())
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read extracted binary: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("extracted binary length=%d mismatch with payload length=%d", len(got), len(payload))
	}
}
