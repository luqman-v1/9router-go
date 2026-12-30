package executor

import "testing"

func TestQoderQueueMaxWaitDefaultPinned(t *testing.T) {
	t.Setenv(QoderModelQueueMaxWaitEnv, "")
	if got := qoderQueueMaxWaitMs(); got != 120000 {
		t.Fatalf("qoderQueueMaxWaitMs() = %d, want 120000", got)
	}
	t.Setenv(QoderModelQueueMaxWaitEnv, "45000")
	if got := qoderQueueMaxWaitMs(); got != 45000 {
		t.Fatalf("env override = %d, want 45000", got)
	}
}
