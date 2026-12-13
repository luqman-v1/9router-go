package aws

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveProfile_WaiterRetriesCleanlyAfterLeaderFailure(t *testing.T) {
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32

	loader := func(_ context.Context, _ string) (Credentials, *time.Time, error) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			return Credentials{}, nil, errors.New("transient sso failure")
		}
		return Credentials{AccessKeyID: "AKIARETRY", SecretAccessKey: "secret-retry"}, nil, nil
	}
	r := NewResolverWithLoader(loader, noEnv, fixedNow(now))

	var leaderErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, leaderErr = r.Resolve(context.Background(), ProfileInput{Profile: "prod"})
	}()

	<-firstStarted
	const waiters = 3
	results := make([]Resolved, waiters)
	errs := make([]error, waiters)
	for i := range waiters {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = r.Resolve(context.Background(), ProfileInput{Profile: "prod"})
		}(i)
	}
	time.Sleep(30 * time.Millisecond)
	close(releaseFirst)
	wg.Wait()

	if leaderErr == nil {
		t.Fatal("leader Resolve() succeeded, want transient failure")
	}
	for i := range waiters {
		if errs[i] != nil {
			t.Fatalf("waiter %d Resolve() error = %v, want retry success", i, errs[i])
		}
		if results[i].Credentials.AccessKeyID != "AKIARETRY" {
			t.Errorf("waiter %d AccessKeyID = %q, want AKIARETRY", i, results[i].Credentials.AccessKeyID)
		}
	}
}
