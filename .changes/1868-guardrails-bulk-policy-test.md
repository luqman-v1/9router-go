### test(guardrails): pin one bulk policy read per request

`TestV1ChainReadsSettingsOnceAndSkipsPerRequestKeyWrite` still asserted the
pre-#1840 cost: six guardrail policy queries for three requests (global +
apikey per request). #1840 resolves the whole scope chain from one bulk
statement, so three requests now run three — the test has failed on `main`
since that merge and took the `test`, `Race detector` and `Coverage` jobs
down with it (#1866).

The contract the test protects is unchanged and still asserted: one settings
read per request, one policy-chain read per request, no `apiKeys` usage
UPDATE inside the flush interval. The assertion now sits inside the request
loop and pins the per-request delta to exactly `1`, which is stronger than
the old total — a regression to per-scope resolution fails on the first
request and names the count.

Verified both directions: with the bulk path live the test passes; with it
disabled locally it fails with `request 0 ran 2 guardrail policy queries,
want 1`.

Refs #1840, closes #1866
