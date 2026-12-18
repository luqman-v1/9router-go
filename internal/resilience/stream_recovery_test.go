package resilience

import "testing"

// The env switch wins in either direction over the database value, so an
// operator can force a feature on or off without a settings write.
func TestUpdateStreamRecoverySettingsEnvWins(t *testing.T) {
	t.Cleanup(func() {
		UpdateStreamRecoverySettings(false, false)
	})

	UpdateStreamRecoverySettings(true, true)
	if !StreamRecoveryEnabled() || !LengthContinuationEnabled() {
		t.Fatalf("database opt-in lost")
	}

	t.Setenv(EnvStreamRecovery, "0")
	t.Setenv(EnvLengthContinuation, "off")
	UpdateStreamRecoverySettings(true, true)
	if StreamRecoveryEnabled() || LengthContinuationEnabled() {
		t.Fatalf("env override to off ignored")
	}

	t.Setenv(EnvStreamRecovery, "1")
	UpdateStreamRecoverySettings(false, false)
	if !StreamRecoveryEnabled() {
		t.Fatalf("env override to on ignored")
	}
	if LengthContinuationEnabled() {
		t.Fatalf("unrelated env leaked across flags")
	}
}
