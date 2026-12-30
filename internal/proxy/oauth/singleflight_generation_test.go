package oauth

import (
	"errors"
	"sync/atomic"
	"testing"
)

func TestRunRefresh_RefreshesAgainAfterSuccessAndRetriesAfterFailure(t *testing.T) {
	ResetRefreshSlots()
	t.Cleanup(ResetRefreshSlots)

	t.Run("subsequent expiry triggers a new refresh", func(t *testing.T) {
		var calls atomic.Int32
		out1 := RunRefresh("conn-reexpire",
			func() (bool, error) { return true, nil },
			func() (string, error) { calls.Add(1); return "token-1", nil },
		)
		if out1.Err != nil || out1.Token != "token-1" {
			t.Fatalf("first refresh = %+v, want token-1", out1)
		}

		out2 := RunRefresh("conn-reexpire",
			func() (bool, error) { return true, nil },
			func() (string, error) { calls.Add(1); return "token-2", nil },
		)
		if out2.Err != nil || out2.Token != "token-2" || !out2.Led {
			t.Fatalf("second refresh = %+v, want token-2 (Led=true)", out2)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("refreshFn called %d times, want 2", got)
		}
	})

	t.Run("transient failure does not poison future refreshes", func(t *testing.T) {
		var calls atomic.Int32
		transient := errors.New("503 upstream unavailable")
		out1 := RunRefresh("conn-transient",
			func() (bool, error) { return true, nil },
			func() (string, error) { calls.Add(1); return "", transient },
		)
		if !errors.Is(out1.Err, transient) {
			t.Fatalf("first refresh err = %v, want %v", out1.Err, transient)
		}

		out2 := RunRefresh("conn-transient",
			func() (bool, error) { return true, nil },
			func() (string, error) { calls.Add(1); return "recovered-token", nil },
		)
		if out2.Err != nil || out2.Token != "recovered-token" {
			t.Fatalf("retry refresh = %+v, want recovered-token with nil err", out2)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("refreshFn called %d times, want 2", got)
		}
	})
}
