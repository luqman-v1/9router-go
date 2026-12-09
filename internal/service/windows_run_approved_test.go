package service

import (
	"errors"
	"testing"
)

func TestWindowsRunStartupApprovedState(t *testing.T) {
	t.Run("status reports Enabled false when StartupApproved disables entry", func(t *testing.T) {
		stubHost(t, hostStub{goos: "windows", nonElevated: true})
		stubWindowsRun(t, map[string]string{windowsTaskName: `"C:\9router-go.exe" start`})

		prevApproved := windowsRunApproved
		windowsRunApproved = func(string) (bool, error) { return false, nil }
		t.Cleanup(func() { windowsRunApproved = prevApproved })

		info, ok := statusWindowsRun()
		if !ok {
			t.Fatal("statusWindowsRun() ok = false, want true when Run entry exists")
		}
		if info.Enabled {
			t.Errorf("Info.Enabled = true, want false when StartupApproved disables entry")
		}
	})

	t.Run("status fails open to Enabled true when StartupApproved read errors", func(t *testing.T) {
		stubHost(t, hostStub{goos: "windows", nonElevated: true})
		stubWindowsRun(t, map[string]string{windowsTaskName: `"C:\9router-go.exe" start`})

		prevApproved := windowsRunApproved
		windowsRunApproved = func(string) (bool, error) { return false, errors.New("registry read error") }
		t.Cleanup(func() { windowsRunApproved = prevApproved })

		info, ok := statusWindowsRun()
		if !ok {
			t.Fatal("statusWindowsRun() ok = false, want true when Run entry exists")
		}
		if !info.Enabled {
			t.Errorf("Info.Enabled = false on StartupApproved read error, want fail-open true")
		}
	})

	t.Run("install clears disabled StartupApproved override and restores Enabled true", func(t *testing.T) {
		stubHost(t, hostStub{goos: "windows", nonElevated: true})
		stubWindowsRun(t, nil)

		approved := false
		prevApproved, prevClear := windowsRunApproved, windowsRunClearApproved
		windowsRunApproved = func(string) (bool, error) { return approved, nil }
		windowsRunClearApproved = func(string) error {
			approved = true
			return nil
		}
		t.Cleanup(func() {
			windowsRunApproved = prevApproved
			windowsRunClearApproved = prevClear
		})

		info, err := installWindowsRun(`C:\9router-go.exe`, nil)
		if err != nil {
			t.Fatalf("installWindowsRun() error = %v", err)
		}
		if !info.Enabled {
			t.Errorf("install Info.Enabled = false, want true")
		}
		status, ok := statusWindowsRun()
		if !ok || !status.Enabled {
			t.Fatalf("status after install = (%+v, %v), want ok=true Enabled=true", status, ok)
		}
	})

	t.Run("uninstall clears StartupApproved override when deleting Run value", func(t *testing.T) {
		stubHost(t, hostStub{goos: "windows", nonElevated: true})
		stubWindowsRun(t, map[string]string{windowsTaskName: `"C:\9router-go.exe" start`})

		cleared := 0
		prevClear := windowsRunClearApproved
		windowsRunClearApproved = func(string) error {
			cleared++
			return nil
		}
		t.Cleanup(func() { windowsRunClearApproved = prevClear })

		if _, ok := uninstallWindowsRun(); !ok {
			t.Fatal("uninstallWindowsRun() ok = false, want true")
		}
		if cleared != 1 {
			t.Errorf("windowsRunClearApproved called %d times, want 1", cleared)
		}
	})
}
