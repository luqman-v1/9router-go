//go:build windows

package service

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

func TestDefaultWindowsRunRegistryRoundTrip(t *testing.T) {
	prevKeyPath := windowsRunKeyPath
	tempKey := fmt.Sprintf(`Software\9router-go-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	windowsRunKeyPath = tempKey
	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.CURRENT_USER, tempKey)
		windowsRunKeyPath = prevKeyPath
	})

	if val, ok, err := defaultWindowsRunRead(windowsTaskName); err != nil || ok || val != "" {
		t.Fatalf("initial read = (%q, %v, %v), want empty absent", val, ok, err)
	}

	const wantCmd = `"C:\Program Files\9router-go\9router-go.exe" start`
	if err := defaultWindowsRunWrite(windowsTaskName, wantCmd); err != nil {
		t.Fatalf("defaultWindowsRunWrite: %v", err)
	}

	val, ok, err := defaultWindowsRunRead(windowsTaskName)
	if err != nil || !ok || val != wantCmd {
		t.Fatalf("read after write = (%q, %v, %v), want (%q, true, nil)", val, ok, err, wantCmd)
	}

	deleted, err := defaultWindowsRunDelete(windowsTaskName)
	if err != nil || !deleted {
		t.Fatalf("first delete = (%v, %v), want (true, nil)", deleted, err)
	}

	deleted, err = defaultWindowsRunDelete(windowsTaskName)
	if err != nil || deleted {
		t.Fatalf("second delete = (%v, %v), want (false, nil)", deleted, err)
	}

	_ = defaultWindowsIsElevated()
}

func TestDefaultWindowsRunStartupApprovedRoundTrip(t *testing.T) {
	prevKeyPath := windowsStartupApprovedRunKeyPath
	tempKey := fmt.Sprintf(`Software\9router-go-approved-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	windowsStartupApprovedRunKeyPath = tempKey
	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.CURRENT_USER, tempKey)
		windowsStartupApprovedRunKeyPath = prevKeyPath
	})

	if ok, err := defaultWindowsRunApproved(windowsTaskName); err != nil || !ok {
		t.Fatalf("absent StartupApproved = (%v, %v), want (true, nil)", ok, err)
	}

	k, _, err := registry.CreateKey(registry.CURRENT_USER, tempKey, registry.SET_VALUE)
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	defer k.Close()

	if err := k.SetBinaryValue(windowsTaskName, []byte{0x02, 0x00, 0x00, 0x00}); err != nil {
		t.Fatalf("SetBinaryValue(enabled): %v", err)
	}
	if ok, err := defaultWindowsRunApproved(windowsTaskName); err != nil || !ok {
		t.Fatalf("enabled StartupApproved (0x02) = (%v, %v), want (true, nil)", ok, err)
	}

	if err := k.SetBinaryValue(windowsTaskName, []byte{0x03, 0x00, 0x00, 0x00}); err != nil {
		t.Fatalf("SetBinaryValue(disabled): %v", err)
	}
	if ok, err := defaultWindowsRunApproved(windowsTaskName); err != nil || ok {
		t.Fatalf("disabled StartupApproved (0x03) = (%v, %v), want (false, nil)", ok, err)
	}

	if err := defaultWindowsRunClearApproved(windowsTaskName); err != nil {
		t.Fatalf("defaultWindowsRunClearApproved: %v", err)
	}
	if ok, err := defaultWindowsRunApproved(windowsTaskName); err != nil || !ok {
		t.Fatalf("after clear StartupApproved = (%v, %v), want (true, nil)", ok, err)
	}
}
