package main

import (
	"debug/pe"
	"testing"
)

// The linker picks up a *_windows_amd64.syso only by its name and location, and
// a missing one is not a build error: the .exe just goes back to the blank
// default icon. This pins that both Windows binaries carry one.
func TestWindowsIconResourceIsLinkable(t *testing.T) {
	for _, path := range []string{
		"rsrc_windows_amd64.syso",
		"../9router-tray/rsrc_windows_amd64.syso",
	} {
		t.Run(path, func(t *testing.T) {
			f, err := pe.Open(path)
			if err != nil {
				t.Fatalf("open resource object: %v", err)
			}
			defer f.Close()
			if f.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
				t.Errorf("machine = %#x, want amd64", f.Machine)
			}
			var size uint32
			for _, s := range f.Sections {
				if s.Name == ".rsrc" || s.Name == ".rsrc$01" || s.Name == ".rsrc$02" {
					size += s.Size
				}
			}
			if size == 0 {
				t.Error("no .rsrc data, the .exe would have no icon")
			}
		})
	}
}
