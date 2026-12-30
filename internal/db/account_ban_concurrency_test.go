package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestAccountBanConcurrentFailuresOnBothEngines(t *testing.T) {
	run := func(t *testing.T, repo *Repo) {
		const id = "pgprobe-account-ban-concurrent"
		stamp := time.Now().UTC().Format(time.RFC3339)
		mustExec(t, repo.db, `INSERT INTO providerConnections (id, provider, authType, data, createdAt, updatedAt) VALUES (?, 'openai', 'apikey', '{"other":"kept"}', ?, ?)`, id, stamp, stamp)
		t.Cleanup(func() { _, _ = repo.db.Exec(`DELETE FROM providerConnections WHERE id = ?`, id) })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, _, err := repo.RecordConnectionAccountBanFailure(ctx, id); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled record error = %v", err)
		}
		const n = 24
		start := make(chan struct{})
		type result struct {
			count int
			err   error
		}
		results := make(chan result, n)
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, count, err := repo.RecordConnectionAccountBanFailure(t.Context(), id)
				results <- result{count, err}
			}()
		}
		close(start)
		wg.Wait()
		close(results)
		seen := make(map[int]bool)
		for result := range results {
			if result.err != nil {
				t.Errorf("record: %v", result.err)
				continue
			}
			if result.count < 1 || result.count > n || seen[result.count] {
				t.Errorf("duplicate or invalid count %d", result.count)
			}
			seen[result.count] = true
		}
		if got := repo.GetConnectionAccountBanFailures(id); got != n {
			t.Errorf("final count = %d, want %d", got, n)
		}
		var data string
		if err := repo.db.QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, id).Scan(&data); err != nil {
			t.Fatal(err)
		}
		raw, ok := parseConnData(data)
		if !ok || raw["other"] != "kept" {
			t.Errorf("unrelated data lost: %s", data)
		}
	}
	t.Run("sqlite", func(t *testing.T) { repo, cleanup := setupHealthConnTestDB(t); defer cleanup(); run(t, repo) })
	t.Run("postgres", func(t *testing.T) { run(t, pgProbeRepo(t)) })
}
