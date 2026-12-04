package chat

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/models"
)

// newMemoKey creates an api key row and returns the key object the access gate
// reads policy for, so the tests exercise the real loader rather than a stub.
func newMemoKey(t *testing.T, h *ChatHandler, id string) *models.APIKey {
	t.Helper()
	if err := h.Repo.CreateApiKey(id, "probe-"+id, "probe "+id, ""); err != nil {
		t.Fatalf("create the key %s: %v", id, err)
	}
	return &models.APIKey{ID: id}
}

// TestAllowedModelsForRequestReadsOncePerKey pins the memo: a request that asks
// the same key's allowlist more than once must hit the later asks from the
// holder, while a different key still reads its own.
func TestAllowedModelsForRequestReadsOncePerKey(t *testing.T) {
	h := newProbeHandler(t)
	key := newMemoKey(t, h, "probe-memo-key")

	ctx := withRequestAllowedModels(context.Background())
	first, err := h.allowedModelsForRequest(ctx, key)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}

	// Change the policy behind the loader's back. A memoized answer still holds
	// for this request; a re-read would see the deletion.
	if err := h.Repo.SetAllowedModels(key.ID, []string{"changed-model"}); err != nil {
		t.Fatalf("delete the key's allowlist: %v", err)
	}
	for range 3 {
		again, err := h.allowedModelsForRequest(ctx, key)
		if err != nil {
			t.Fatalf("memoized read: %v", err)
		}
		if &again == nil || len(again) != len(first) {
			t.Fatalf("the memo answered %v after the rows changed, want the %v it first returned", again, first)
		}
	}

	// A different key inside the same request is not served this one's answer.
	other := newMemoKey(t, h, "probe-memo-key-2")
	if err := h.Repo.SetAllowedModels(other.ID, []string{"other-model"}); err != nil {
		t.Fatalf("set the second key's allowlist: %v", err)
	}
	second, err := h.allowedModelsForRequest(ctx, other)
	if err != nil {
		t.Fatalf("second key read: %v", err)
	}
	if len(second) != 1 || second[0] != "other-model" {
		t.Fatalf("the second key answered %v, want [other-model]", second)
	}
}

// TestAllowedModelsForRequestWithoutAHolderReadsEveryTime pins the path outside a
// request: a context with no holder must keep reading per call, so background
// callers see fresh policy rather than a memo that is not theirs.
func TestAllowedModelsForRequestWithoutAHolderReadsEveryTime(t *testing.T) {
	h := newProbeHandler(t)
	key := newMemoKey(t, h, "probe-nomemo-key")

	if err := h.Repo.SetAllowedModels(key.ID, []string{"changed-model"}); err != nil {
		t.Fatalf("change the key's allowlist: %v", err)
	}
	// No holder, so every read goes to the loader and every read sees the change.
	for range 3 {
		got, err := h.allowedModelsForRequest(context.Background(), key)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if len(got) != 1 || got[0] != "changed-model" {
			t.Fatalf("without a holder the loader answered %v, want [changed-model]", got)
		}
	}
}

// TestAllowedModelsForRequestMemoizesFailClosed pins the security half: a policy
// read that failed must keep failing for the rest of the request. A memo that
// served a failure once and then succeeded would turn a fail-closed read into a
// fail-open one on the retry.
func TestAllowedModelsForRequestMemoizesFailClosed(t *testing.T) {
	h := newProbeHandler(t)
	key := newMemoKey(t, h, "probe-failclosed")

	// Seat the failure the loader would produce, then ask twice. Both asks must
	// answer with that failure and nothing may be read to reach it: a memo that
	// re-read would have to succeed, because the key's rows are intact.
	ctx := context.WithValue(context.Background(), requestAllowedModelsKey{}, &requestAllowedModelsHolder{
		byKey: map[string]allowedModelsEntry{
			key.ID: {err: errors.New("policy read failed")},
		},
	})
	if _, err := h.allowedModelsForRequest(ctx, key); err == nil {
		t.Fatal("the memoized failure was dropped: a failed policy read must keep failing for the request")
	}
	if _, err := h.allowedModelsForRequest(ctx, key); err == nil {
		t.Fatal("the second ask answered without the memoized failure")
	}
	if fresh, err := h.allowedModelsForRequest(context.Background(), key); err != nil || len(fresh) != 0 {
		t.Fatalf("without the holder the loader answered (%v, %v); the test's failure came from the memo, not the rows", fresh, err)
	}
}

// TestAllowedModelsForRequestHandlesNoKey pins the early return: no key means no
// policy to read, and none of this may depend on a holder being present.
func TestAllowedModelsForRequestHandlesNoKey(t *testing.T) {
	h := newProbeHandler(t)
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"with a holder", withRequestAllowedModels(context.Background())},
		{"without a holder", context.Background()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patterns, err := h.allowedModelsForRequest(tc.ctx, nil)
			if err != nil || patterns != nil {
				t.Fatalf("nil key gave (%v, %v), want (nil, nil)", patterns, err)
			}
			patterns, err = h.allowedModelsForRequest(tc.ctx, &models.APIKey{})
			if err != nil || patterns != nil {
				t.Fatalf("empty key gave (%v, %v), want (nil, nil)", patterns, err)
			}
		})
	}
}

// TestWithRequestMemosInstallsTheAllowlistHolder pins that a request built by the
// shared installer gets the memo, which is what makes the access gate's repeated
// asks hits rather than reads.
func TestWithRequestMemosInstallsTheAllowlistHolder(t *testing.T) {
	ctx := withRequestMemos(context.Background())
	first, ok := ctx.Value(requestAllowedModelsKey{}).(*requestAllowedModelsHolder)
	if !ok {
		t.Fatal("withRequestMemos did not install the allowlist holder")
	}
	// And a second install keeps the first holder, so a nested call cannot drop
	// entries already memoized.
	got, _ := withRequestAllowedModels(ctx).Value(requestAllowedModelsKey{}).(*requestAllowedModelsHolder)
	if first != got {
		t.Fatal("re-installing the allowlist memo dropped the holder already in the context")
	}
}

// TestEnforceModelAccessReadsTheAllowlistOnceAcrossManyModels is the end-to-end
// shape: one request that checks access for several models must not re-read the
// policy per model, because the fallback path asks once per attempt.
func TestEnforceModelAccessReadsTheAllowlistOnceAcrossManyModels(t *testing.T) {
	h := newProbeHandler(t)
	key := newMemoKey(t, h, "probe-e2e-id")

	if err := h.Repo.SetAllowedModels(key.ID, []string{"mock-model"}); err != nil {
		t.Fatalf("set the key's allowlist: %v", err)
	}

	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	// One context for the whole request: the installer is idempotent, so this is
	// the holder every ask in the request shares, exactly as a real request does.
	ctx := withRequestMemos(r.Context())
	for range 3 {
		if err := h.checkModelAccessCtx(ctx, key, "mock-model"); err != nil {
			t.Fatalf("check: %v", err)
		}
	}

	// Change the rows. The memoized answer still holds for the rest of this
	// request, which is what the fallback path depends on: a key allowed at the
	// start of a request stays allowed through its attempts.
	if err := h.Repo.SetAllowedModels(key.ID, []string{"other-model"}); err != nil {
		t.Fatalf("change the key's allowlist: %v", err)
	}
	for range 3 {
		if err := h.checkModelAccessCtx(ctx, key, "mock-model"); err != nil {
			t.Fatalf("check after the change: %v", err)
		}
	}

	// And a context with no holder — the next request — sees the new policy, so
	// the memo never outlives the request that populated it.
	var notAllowed *ErrModelNotAllowed
	if err := h.checkModelAccessCtx(context.Background(), key, "mock-model"); !errors.As(err, &notAllowed) {
		t.Fatalf("the next request answered %v, want ErrModelNotAllowed", err)
	}
}
