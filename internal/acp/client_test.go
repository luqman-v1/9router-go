package acp

import (
	"context"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// Start on context.Background() (the agy warm pool spawns workers exactly so)
// must not leave a watcher goroutine blocked on the nil ctx.Done() channel
// after the client is closed.
func TestStartNonCancellableContextNoWatcherLeak(t *testing.T) {
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Skip("cat not available")
	}
	const n = 5
	before := runtime.NumGoroutine()
	clients := make([]*Client, 0, n)
	for range n {
		c, err := Start(context.Background(), exec.Command(cat))
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, c)
	}
	for _, c := range clients {
		c.Close()
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before+1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("goroutine leak: NumGoroutine = %d, baseline %d; Start leaks one watcher per non-cancellable worker", runtime.NumGoroutine(), before)
}

// A cancellable context must still close the client when it fires.
func TestStartCancellableContextWatcherClosesClient(t *testing.T) {
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Skip("cat not available")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, err := Start(ctx, exec.Command(cat))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled context did not close the client")
	}
	c.Close()
}
