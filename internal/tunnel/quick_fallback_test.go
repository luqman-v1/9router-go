package tunnel

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// startFakeUDPResolver serves synthetic DNS answers on loopback so tests can
// pin how HTTP probes and worker registration resolve hostnames without
// touching external DNS servers.
func startFakeUDPResolver(t *testing.T, answerLoopback bool) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake dns udp: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })

	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, readErr := pc.ReadFrom(buf)
			if readErr != nil {
				return
			}
			resp := buildFakeDNSReply(buf[:n], answerLoopback)
			if resp != nil {
				_, _ = pc.WriteTo(resp, addr)
			}
		}
	}()

	return pc.LocalAddr().String()
}

func buildFakeDNSReply(req []byte, answerLoopback bool) []byte {
	if len(req) < 12 {
		return nil
	}
	pos := 12
	for pos < len(req) {
		l := int(req[pos])
		pos++
		if l == 0 {
			break
		}
		if pos+l > len(req) {
			return nil
		}
		pos += l
	}
	if pos+4 > len(req) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(req[pos : pos+2])
	qend := pos + 4

	resp := make([]byte, qend)
	copy(resp[:12], req[:12])
	copy(resp[12:qend], req[12:qend])
	// RD bit copied from query, RA=1, QR=1.
	rd := req[2] & 0x01
	binary.BigEndian.PutUint16(resp[4:6], 1) // QDCOUNT
	binary.BigEndian.PutUint16(resp[6:8], 0) // ANCOUNT
	binary.BigEndian.PutUint16(resp[8:10], 0)
	binary.BigEndian.PutUint16(resp[10:12], 0)

	if !answerLoopback {
		resp[2] = 0x80 | rd
		resp[3] = 0x83 // NXDOMAIN
		return resp
	}

	resp[2] = 0x80 | rd
	resp[3] = 0x80 // NOERROR
	if qtype != 1 {
		return resp
	}

	binary.BigEndian.PutUint16(resp[6:8], 1) // 1 A record answer
	ans := []byte{
		0xc0, 0x0c, // pointer to QNAME at offset 12
		0x00, 0x01, // TYPE A
		0x00, 0x01, // CLASS IN
		0x00, 0x00, 0x00, 0x3c, // TTL 60s
		0x00, 0x04, // RDLENGTH 4
		127, 0, 0, 1,
	}
	return append(resp, ans...)
}

func resetTunnelTestGlobals(t *testing.T) {
	t.Helper()
	origWorker := WorkerURL()
	origTimeout := healthTimeout
	origDNS := publicDNSServers
	origLookPath := binLookPathFn
	origSpawn := spawnFn
	origKillPort := killByPortFn

	t.Cleanup(func() {
		SetWorkerURL(origWorker)
		healthTimeout = origTimeout
		publicDNSServers = origDNS
		binLookPathFn = origLookPath
		spawnFn = origSpawn
		killByPortFn = origKillPort
		svc.mu.Lock()
		svc.spawnInProgress = false
		svc.cancelToken = &cancelToken{}
		svc.activePort = 0
		svc.mu.Unlock()
	})
}

func TestEnableQuickTunnelProbesTunnelURLWhenWorkerRegisterFails(t *testing.T) {
	isolateDataDir(t)
	resetTunnelTestGlobals(t)

	nxDNS := startFakeUDPResolver(t, false)
	publicDNSServers = []string{nxDNS}

	workerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "worker unavailable", http.StatusBadGateway)
	}))
	defer workerSrv.Close()
	SetWorkerURL(workerSrv.URL)

	tunnelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer tunnelSrv.Close()

	fakeBin := filepath.Join(t.TempDir(), binaryName())
	if err := os.WriteFile(fakeBin, append(magicFor()[0], make([]byte, minBinarySize)...), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	binLookPathFn = func(string) (string, error) { return fakeBin, nil }
	killByPortFn = func(int) {}
	spawnFn = func(_ string, opts SpawnOptions) (*SpawnResult, error) {
		if !opts.QuickTunnel {
			return nil, fmt.Errorf("expected QuickTunnel=true")
		}
		return &SpawnResult{TunnelURL: tunnelSrv.URL}, nil
	}
	healthTimeout = 2 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()

	res, err := Enable(ctx, Options{})
	if err != nil {
		t.Fatalf("Enable failed even though tunnelUrl answered healthy: %v", err)
	}
	if res == nil || !res.Success || res.TunnelURL != tunnelSrv.URL {
		t.Fatalf("Enable = %+v, want success with tunnelUrl=%s", res, tunnelSrv.URL)
	}
}

func TestTunnelHTTPClientsUsePublicDNSFallback(t *testing.T) {
	isolateDataDir(t)
	resetTunnelTestGlobals(t)

	dnsAddr := startFakeUDPResolver(t, true)
	publicDNSServers = []string{dnsAddr}

	var registerHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/tunnel/register":
			registerHits.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, err := neturl.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	port := u.Port()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	probeTarget := fmt.Sprintf("http://quick-dns-test.invalid:%s", port)
	if !ProbeURLAlive(ctx, probeTarget) {
		t.Fatalf("ProbeURLAlive(%s) = false, want true via publicDNSServers fallback", probeTarget)
	}

	SetWorkerURL(fmt.Sprintf("http://worker-dns-test.invalid:%s", port))
	registerURL("abc123", "https://example.trycloudflare.com")
	if got := registerHits.Load(); got != 1 {
		t.Fatalf("worker register hits = %d, want 1 via publicDNSServers fallback", got)
	}
}
