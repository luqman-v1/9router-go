//go:build darwin

package proc

import (
	"os"
	"os/exec"
	"testing"
)

func TestExecutableDarwinUsesRequestedPID(t *testing.T) {
	self, err := SelfExecutable()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Executable(os.Getpid())
	if err != nil || !sameExecutable(got, self) {
		t.Fatalf("Executable(self) = %q, %v; want %q", got, err, self)
	}

	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	got, err = Executable(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("Executable(child): %v", err)
	}
	if !sameExecutable(got, "/bin/sleep") || sameExecutable(got, self) {
		t.Fatalf("Executable(child) = %q, want /bin/sleep and not %q", got, self)
	}
}
