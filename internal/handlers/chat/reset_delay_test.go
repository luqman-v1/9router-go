package chat

import (
	"testing"
	"time"
)

func TestExtractResetDuration_GoogleRPCDetails(t *testing.T) {
	body := []byte(`{
  "error": {
    "code": 429,
    "message": "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h12m28s.",
    "status": "RESOURCE_EXHAUSTED",
    "details": [
      {
        "@type": "type.googleapis.com/google.rpc.ErrorInfo",
        "reason": "QUOTA_EXHAUSTED",
        "domain": "cloudcode-pa.googleapis.com",
        "metadata": {
          "uiMessage": "true",
          "model": "gemini-3.8-flash-tiered",
          "quotaResetDelay": "1h12m28.109534319s"
        }
      }
    ]
  }
}`)

	dur, ok := extractResetDuration(body)
	if !ok {
		t.Fatalf("expected extractResetDuration to succeed")
	}

	expectedMin := 1*time.Hour + 12*time.Minute + 28*time.Second
	expectedMax := 1*time.Hour + 12*time.Minute + 29*time.Second
	if dur < expectedMin || dur > expectedMax {
		t.Errorf("expected duration around 1h12m28s, got %v", dur)
	}

	retryAfter := extractRetryAfter(body)
	if retryAfter == "" {
		t.Errorf("expected non-empty retryAfter from Google RPC body")
	}
}

// TestExtractResetDuration_SnakeCaseMetadata pins the snake_case quota_reset_delay
// alias against inert (non-network) fixtures. The existing valid camelCase
// result is unchanged when both keys are present (camelCase wins), and the
// 5s..2h clamp still applies to the snake_case carrier.
func TestExtractResetDuration_SnakeCaseMetadata(t *testing.T) {
	body := []byte(`{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","metadata":{"quota_reset_delay":"90s"}}]}}`)
	dur, ok := extractResetDuration(body)
	if !ok {
		t.Fatalf("expected extractResetDuration to succeed on snake_case quota_reset_delay")
	}
	if dur != 90*time.Second {
		t.Errorf("expected 90s, got %v", dur)
	}

	// Mixed keys: an existing valid camelCase value must be unchanged, i.e.
	// camelCase wins over snake_case.
	bodyCamel := []byte(`{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","metadata":{"quotaResetDelay":"120s","quota_reset_delay":"300s"}}]}}`)
	durCamel, ok := extractResetDuration(bodyCamel)
	if !ok {
		t.Fatalf("expected extractResetDuration to succeed when both keys present")
	}
	if durCamel != 120*time.Second {
		t.Errorf("expected camelCase 120s to take precedence, got %v", durCamel)
	}

	// The clamp is unchanged for the snake_case carrier: sub-5s floors to
	// minResetCooldown and >2h ceilings to maxResetCooldown.
	bodyShort := []byte(`{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","metadata":{"quota_reset_delay":"1s"}}]}}`)
	if durShort, ok := extractResetDuration(bodyShort); !ok || durShort != minResetCooldown {
		t.Errorf("snake_case sub-5s = (%v, %v), want (%v, true)", durShort, ok, minResetCooldown)
	}
	bodyLong := []byte(`{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","metadata":{"quota_reset_delay":"720h"}}]}}`)
	if durLong, ok := extractResetDuration(bodyLong); !ok || durLong != maxResetCooldown {
		t.Errorf("snake_case >2h = (%v, %v), want (%v, true)", durLong, ok, maxResetCooldown)
	}
}

func TestExtractResetDuration_TextMessage(t *testing.T) {
	body := []byte(`{"error":{"message":"Rate limit exceeded. Resets in 45m30s. Try again later."}}`)
	dur, ok := extractResetDuration(body)
	if !ok {
		t.Fatalf("expected extractResetDuration to succeed on message text")
	}
	expected := 45*time.Minute + 30*time.Second
	if dur != expected {
		t.Errorf("expected 45m30s, got %v", dur)
	}
}

func TestExtractResetDuration_CodeBuddyDate(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	future := time.Now().In(cst).Add(25 * time.Minute)
	futureStr := future.Format("2006-01-02 15:04:05")
	body := []byte(`{"code":6004,"msg":"模型超出频率限制，恢复时间 ` + futureStr + ` UTC+8"}`)
	dur, ok := extractResetDuration(body)
	if !ok {
		t.Fatalf("expected extractResetDuration to succeed on CodeBuddy date format")
	}
	if dur < 24*time.Minute || dur > 26*time.Minute {
		t.Errorf("expected duration around 25m, got %v", dur)
	}
}

func TestExtractResetDuration_ClampingSafety(t *testing.T) {
	// Case 1: Extremely long duration (> 2 hours) is clamped to maxResetCooldown (2 hours) to avoid deadlocks.
	bodyLong := []byte(`{"error":{"message":"Resets in 720h."}}`)
	durLong, ok := extractResetDuration(bodyLong)
	if !ok {
		t.Fatalf("expected ok for long duration")
	}
	if durLong != maxResetCooldown {
		t.Errorf("expected clamped to %v, got %v", maxResetCooldown, durLong)
	}

	// Case 2: Sub-5s duration is clamped to minResetCooldown (5s)
	bodyShort := []byte(`{"error":{"message":"Resets in 1s."}}`)
	durShort, ok := extractResetDuration(bodyShort)
	if !ok {
		t.Fatalf("expected ok for short duration")
	}
	if durShort != minResetCooldown {
		t.Errorf("expected clamped to %v, got %v", minResetCooldown, durShort)
	}
}

func TestBlockAntigravityModelUntil_Safety(t *testing.T) {
	ClearAntigravityQuotaCache()
	connID := "test-conn-123"
	// The 3.7 family shares one backend id across its tiers, so a block on one
	// tier must block the whole family.
	model := "gemini-3.7-flash-low"

	// Initially not blocked
	if IsAntigravityModelBlocked(connID, model) {
		t.Errorf("expected not blocked initially")
	}

	// Block for 1 hour
	resetAt := time.Now().UTC().Add(1 * time.Hour)
	BlockAntigravityModelUntil(connID, model, resetAt)

	// Model should now be blocked
	if !IsAntigravityModelBlocked(connID, model) {
		t.Errorf("expected model %s to be blocked", model)
	}

	// Its canonical backend must also be blocked
	if !IsAntigravityModelBlocked(connID, "gemini-3.7-flash-tiered") {
		t.Errorf("expected canonical model gemini-3.7-flash-tiered to also be blocked")
	}

	// An expired resetAt should not block
	pastResetAt := time.Now().UTC().Add(-1 * time.Minute)
	BlockAntigravityModelUntil(connID, "gemini-3.7-flash-high", pastResetAt)
	if IsAntigravityModelBlocked(connID, "gemini-3.7-flash-high") {
		t.Errorf("expected expired resetAt not to block")
	}
}
