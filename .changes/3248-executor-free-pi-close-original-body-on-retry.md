### fix(executor): close original response body before free-pi ownership retry
- why: defer closing resp.Body captured resp by reference, so reassigning resp = retried leaked the original response body and double-closed the retry body
- what: capture firstBody and retryBody before deferring Close in internal/proxy/executor/free_pi.go; add TestFreePiOwnershipRetryClosesBothBodiesOnce
- how verified: go test ./internal/proxy/executor -run 'TestFreePi' (pass), Windows and Linux go vet (pass), go test ./internal/changelogfrag/... (pass)
