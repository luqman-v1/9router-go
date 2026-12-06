//go:build windows

package service

import (
	"errors"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// windowsStartupApprovedRunKeyPath records per-user Startup Apps enable/disable overrides
// written by Windows Task Manager / Settings without deleting the Run value itself.
// Kept in this windows-tagged file so Linux lint does not flag it unused.
var windowsStartupApprovedRunKeyPath = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`

func defaultWindowsIsElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

func defaultWindowsRunRead(name string) (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKeyPath, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer k.Close()

	val, _, err := k.GetStringValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func defaultWindowsRunWrite(name, value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, windowsRunKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(name, value)
}

func defaultWindowsRunDelete(name string) (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKeyPath, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()

	err = k.DeleteValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func defaultWindowsRunApproved(name string) (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, windowsStartupApprovedRunKeyPath, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()

	val, _, err := k.GetBinaryValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if len(val) > 0 && val[0]&1 != 0 {
		return false, nil
	}
	return true, nil
}

func defaultWindowsRunClearApproved(name string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, windowsStartupApprovedRunKeyPath, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()

	err = k.DeleteValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}
