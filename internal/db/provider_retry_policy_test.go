package db

import "testing"

func TestProviderRetryPolicyFromRaw(t *testing.T) {
	cases := []struct {
		name string
		raw  any
		want *ProviderRetryPolicy
	}{
		{"absent", nil, nil},
		{"wrong shape string", "fast", nil},
		{"wrong shape array", []any{1, 2}, nil},
		{
			"full payload",
			map[string]any{"attempts": float64(5), "delayMs": float64(250), "backoff": float64(2), "jitter": float64(0.25)},
			&ProviderRetryPolicy{Attempts: 5, DelayMs: 250, Backoff: 2, Jitter: 0.25},
		},
		{
			"partial payload keeps the rest at zero",
			map[string]any{"attempts": float64(2)},
			&ProviderRetryPolicy{Attempts: 2},
		},
		{
			"out-of-range values clamp to the ceilings",
			map[string]any{"attempts": float64(99), "delayMs": float64(99999), "backoff": float64(50), "jitter": float64(3)},
			&ProviderRetryPolicy{Attempts: 10, DelayMs: 60000, Backoff: 10, Jitter: 1},
		},
		{
			"negative values clamp to zero, which reads as unset",
			map[string]any{"attempts": float64(-1), "delayMs": float64(-5), "backoff": float64(-2), "jitter": float64(-0.5)},
			nil,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := providerRetryPolicyFromRaw(tt.raw)
			switch {
			case tt.want == nil && got != nil:
				t.Fatalf("got %+v, want nil", got)
			case tt.want != nil && got == nil:
				t.Fatalf("got nil, want %+v", tt.want)
			case tt.want != nil && *got != *tt.want:
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}

	// An object with no usable field is nothing configured, not an inert entry.
	if got := providerRetryPolicyFromRaw(map[string]any{"jitter": "high"}); got != nil {
		t.Errorf("a payload with no numeric field must read as unset, got %+v", got)
	}
}

// The stored policy must survive both readers of the settings blob: the whole
// struct parse (GetSettings) and the request-path raw read (GetProviderOverride).
func TestProviderRetryPolicyRoundTrip(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if err := repo.UpdateSettingsRaw(map[string]any{
		"providerOverrides": map[string]any{
			"groq": map[string]any{
				"retryPolicy": map[string]any{"attempts": 5, "delayMs": 250, "backoff": 2, "jitter": 0.25},
			},
		},
	}); err != nil {
		t.Fatalf("seed retry policy: %v", err)
	}

	settings, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	got := settings.ProviderOverrides["groq"].RetryPolicy
	if got == nil || got.Attempts != 5 || got.DelayMs != 250 || got.Backoff != 2 || got.Jitter != 0.25 {
		t.Errorf("parsed retry policy = %+v, want 5 attempts @250ms backoff 2 jitter 0.25", got)
	}

	ov, err := repo.GetProviderOverride("groq")
	if err != nil {
		t.Fatalf("GetProviderOverride: %v", err)
	}
	if ov == nil || ov.RetryPolicy == nil || ov.RetryPolicy.Attempts != 5 {
		t.Errorf("request-path read = %+v, want the stored policy", ov)
	}
	if other, _ := repo.GetProviderOverride("deepseek"); other != nil && other.RetryPolicy != nil {
		t.Errorf("unconfigured provider must have no policy, got %+v", other.RetryPolicy)
	}

	// Saving headers must not disturb the stored policy, the way it keeps the
	// seat budget and the combo cap: the entry carries several knobs and the
	// header modal only ever writes one of them.
	if err := repo.SetProviderOverride("groq", &ProviderOverrides{Headers: map[string]string{"X-Tenant": "acme"}}); err != nil {
		t.Fatalf("header save: %v", err)
	}
	ov, err = repo.GetProviderOverride("groq")
	if err != nil {
		t.Fatalf("GetProviderOverride after save: %v", err)
	}
	if ov == nil || ov.RetryPolicy == nil || ov.RetryPolicy.Attempts != 5 {
		t.Errorf("retry policy after a header save = %+v, want it kept", ov)
	}
	if ov.Headers["X-Tenant"] != "acme" {
		t.Errorf("headers after save = %v, want the pair just written", ov.Headers)
	}
}
