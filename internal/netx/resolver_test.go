package netx

import (
	"net"
	"testing"
)

func TestServers(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want []string
	}{
		{
			name: "unset leaves the stdlib default",
			env:  "",
			want: nil,
		},
		{
			name: "blank is treated as unset",
			env:  "   ",
			want: nil,
		},
		{
			name: "comma separated with ports",
			env:  "10.0.0.1:53, 1.1.1.1:53",
			want: []string{"10.0.0.1:53", "1.1.1.1:53"},
		},
		{
			name: "bare address gets the default port",
			env:  "10.0.0.1",
			want: []string{"10.0.0.1:53"},
		},
		{
			name: "empty entries are dropped",
			env:  "10.0.0.1:53,, ,8.8.8.8:53",
			want: []string{"10.0.0.1:53", "8.8.8.8:53"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvServers, tt.env)
			got := Servers()
			if len(got) != len(tt.want) {
				t.Fatalf("Servers() = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("Servers()[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestInstallIsIdempotentAndNoOpWithoutServers(t *testing.T) {
	// The process-wide resolver is a singleton: two entry points (main, the
	// daemon) both call Install, and only the first must win. A build with no
	// DNS_SERVERS must leave net.DefaultResolver exactly as it was.
	before := net.DefaultResolver

	t.Run("without servers nothing changes", func(t *testing.T) {
		t.Setenv(EnvServers, "")
		if Install() {
			t.Fatal("Install() = true with DNS_SERVERS unset, want false")
		}
		if net.DefaultResolver != before {
			t.Fatal("Install() replaced net.DefaultResolver with no servers configured")
		}
	})

	t.Run("second install keeps the first resolver", func(t *testing.T) {
		t.Setenv(EnvServers, "10.0.0.1:53")
		if !Install() {
			t.Fatal("Install() = false with servers configured, want true")
		}
		first := net.DefaultResolver
		if !Install() {
			t.Fatal("second Install() = false, want true (idempotent)")
		}
		if net.DefaultResolver != first {
			t.Fatal("second Install() replaced the resolver the first one installed")
		}
	})
}
