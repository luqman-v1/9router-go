package chat

import (
	"testing"

	"9router/proxy/internal/db"
)

// keepTailSampledTrace is the policy behind the LogUsage gate; the
// tail_sampling_test.go rows pin it end to end through the repo.

func TestKeepTailSampledTraceDecision(t *testing.T) {
	cases := []struct {
		name      string
		latencyMs int64
		slowMs    int64
		rate      float64
		roll      float64
		want      bool
	}{
		{"slow kept at zero rate", 6000, 5000, 0, 0.99, true},
		{"boundary latency equals slow kept", 5000, 5000, 0, 0.99, true},
		{"fast dropped at zero rate", 42, 5000, 0, 0.99, false},
		{"fast kept at rate one", 42, 5000, 1, 0.0, true},
		{"fast kept when roll under rate", 42, 5000, 0.5, 0.49, true},
		{"fast dropped when roll at rate", 42, 5000, 0.5, 0.5, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := keepTailSampledTrace(tc.latencyMs, tc.slowMs, tc.rate, tc.roll); got != tc.want {
				t.Errorf("keepTailSampledTrace(%d, %d, %v, %v) = %v, want %v",
					tc.latencyMs, tc.slowMs, tc.rate, tc.roll, got, tc.want)
			}
		})
	}
}

func TestParseTraceTailSamplingSettings(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	if err := repo.UpdateSettingsRaw(map[string]any{
		"traceTailSamplingEnabled": true,
		"traceTailSampleRate":      0.25,
		"traceTailSlowMs":          12000,
	}); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	s, err := repo.GetSettings()
	if err != nil || s == nil {
		t.Fatalf("get settings: %v (s=%v)", err, s)
	}
	if !s.TraceTailSamplingEnabled {
		t.Error("traceTailSamplingEnabled did not parse")
	}
	if s.TraceTailSampleRate == nil || *s.TraceTailSampleRate != 0.25 {
		t.Errorf("traceTailSampleRate did not parse: %v", s.TraceTailSampleRate)
	}
	if s.TraceTailSlowMs != 12000 {
		t.Errorf("traceTailSlowMs parsed as %d, want 12000", s.TraceTailSlowMs)
	}
}

func TestParseTraceTailSamplingUnsetReadsDefault(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	s, err := repo.GetSettings()
	if err != nil || s == nil {
		t.Fatalf("get settings: %v (s=%v)", err, s)
	}
	if s.TraceTailSamplingEnabled {
		t.Error("tail sampling must default off")
	}
	if s.TraceTailSampleRate != nil {
		t.Errorf("unset rate must read nil, got %v", *s.TraceTailSampleRate)
	}
	if s.TraceTailSlowMs != 0 {
		t.Errorf("unset slowMs must read 0, got %d", s.TraceTailSlowMs)
	}
}
