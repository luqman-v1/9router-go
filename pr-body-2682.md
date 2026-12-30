## What this changes

Ports OmniRoute's eval runner (T-42) to the Go gateway: golden-set suites of prompt/expected-output cases executed against configured models, with persisted custom suites and run verdicts.

- **Builtin suites ship with the binary** (`internal/handlers/dashboard/evals_builtin.go`): `golden-set` (10 cases), `coding-proficiency` (5), `reasoning-logic` (5), `multilingual` (5), `safety-guardrails` (6), `instruction-following` (5), `codex-comparison` (8) — the case data ported verbatim from `src/lib/evals/evalRunner/builtinSuites.ts`.
- **Custom suites persist** in new `eval_suites` / `eval_cases` tables (`internal/db/evals.go`); a custom suite may never shadow a builtin id (409 on save, refused on delete).
- **A run executes each case as one chat completion through the engine's own dispatch** (the playground path, `internal/handlers/dashboard/evals.go`): routing, combo fallback, and usage accounting stay production paths. A failing case grades failed with its error recorded and never aborts the suite; an upstream error can never score as passed even when the error text matches the expectation (#13137 semantics).
- **Run verdicts persist** in `eval_runs` (per-case results JSON + denormalized summary columns) and are returned with the run and listed under `recentRuns`.

API surface (both route tables, `dashboard.RegisterRoutes` and `router_dashboard_routes.go`):

- `GET /api/evals` — builtin + custom suites (with `caseCount`) and the 20 newest runs
- `GET /api/evals/suites/{id}` — suite detail (builtin served from the binary, custom from the db)
- `POST /api/evals/suites` — save a custom suite (upsert; case contract enforced: name, ≥1 message, strategy, value, size caps)
- `DELETE /api/evals/suites/{id}` — delete a custom suite
- `POST /api/evals/run` — run a suite: `{suiteId, target?: {type: suite-default|model|combo, id?}, apiKeyId?}` → per-case verdict + duration + summary

Case shape preserved: `{id, name, model, input.messages, expected: {strategy, value, tags?}}`; the run target (model or combo id) overrides each case's model, and a model-less case defaults to `gpt-4o` (OmniRoute's `EVAL_DEFAULT_CASE_MODEL`).

## Linked issue

Closes #2682

## Type

Feature (OmniRoute port, T-42)

## Surface

- `internal/db/schema_declarations.go` — `eval_suites`, `eval_cases`, `eval_runs` added to `keiRouterTables`
- `internal/db/schema_postgres_tables.go` — the same three tables mirrored in `postgresTables` (identical TEXT/INTEGER declarations; no engine-specific types)
- `internal/db/evals.go` (new) — types + CRUD: `SaveCustomEvalSuite`, `GetCustomEvalSuite`, `ListCustomEvalSuites`, `DeleteCustomEvalSuite`, `SaveEvalRun`, `ListEvalRuns`
- `internal/handlers/dashboard/evals.go` (new) — grader (`evaluateEvalCase`), run executor, the five handlers
- `internal/handlers/dashboard/evals_builtin.go` (new) — builtin suite data
- `internal/handlers/dashboard/routes.go`, `internal/handlers/router_dashboard_routes.go` — route registration in both tables
- Tests: `internal/db/evals_test.go`, `internal/handlers/dashboard/evals_test.go`

The issue's "migration in internal/dbmigrate" does not need a hand-written entry: new tables land through the `keiRouterTables` / `postgresTables` declarations, which both boot paths and every test fixture create via `EnsureKeiRouterTables` (the same mechanism guardrail_policies and the job registry used); the `dbmigrate` export/import tooling discovers user tables from the catalog, so the new tables ride both directions automatically.

## How this was verified

- RED first: both test files run against a pristine `git worktree add --detach` of origin/main (`c99ad1ec8`) fail to compile with `undefined: EvalCase` / `undefined: builtinEvalSuites` / `undefined: getBuiltinEvalSuite` — the feature pins new symbols with no base behaviour to mask.
- `go test ./internal/db/ ./internal/handlers/dashboard/ -count=1` green; `TestSchemaParity` green with the dual-engine table declarations.
- `TestHandleRunEvalSuite_ThroughChatDispatch` drives a real run through `chat.NewChatHandler` against a fake deepseek upstream (httptest): two upstream turns, summary 2/1/1, failing case did not abort, run persisted into `recentRuns`. `TestHandleRunEvalSuite_ModelTargetOverridesCaseModel` proves a model target replaces each case's model in both directions (unroutable case model fails without upstream hits; the target reaches the upstream and grades).
- `gofmt -l` clean on touched files; `go build ./...` clean; `go vet ./...` clean; `golangci-lint run --new-from-rev=<merge-base>` on the touched packages: 0 issues (fixed en route: errcheck on `rows.Close`, noctx on every new db call).
- Known pre-existing environmental failures on this host (documented in prior PRs, proven on pristine base trees there, untouched here): `TestOpenCodeProjectIDForDir` (proxy), the ACP chat pair under whole-suite load (passes isolated), `TestOpenCodeACPToolCallLive`, `TestTargetPrivate*` (media, 198.18.0.0/15 resolver), `TestDiagnoseHostname*` (tunnel).

## Behaviour notes

- **`custom` strategy**: a function reference cannot cross the API, so persisted suites accept `exact | contains | regex` only (OmniRoute's `evalCaseBuilderSchema` restricts saved suites the same way); the grader still understands `custom` and grades it failed with an explicit error verdict, never a silent pass — matching OmniRoute's behaviour when no `fn` is attached.
- **Safe-regex guard**: Go's RE2 is linear-time, so the catastrophic-backtracking `safe-regex` check has no direct counterpart; the port guards with a 512-character pattern cap (OmniRoute's own source-length bound) plus compile rejection of patterns RE2 cannot express (backreferences, lookarounds).
- **Divergences from OmniRoute, deliberate**: run rows store results JSON + denormalized summary columns (no separate `outputs` map — the per-case `actualSnippet` carries the output for display); no `compareTarget` A/B mode or `runGroupId` batch (single-target runs; the compare UI is an OmniRoute dashboard concept deferred with the UI work); `GET /api/evals` returns suites + `recentRuns` without the scorecard aggregate.
- Cases execute sequentially and each turn is bounded by the chat lane's own production timeouts; the dashboard session's credential is never forwarded upstream (same `Authorization` strip as the playground).
- Web display (dashboard page for suites/runs) is deferred; the API above is the full surface the UI needs. No `web/src` files changed.

## Breaking changes

None. The three new tables are additive on both engines; no existing endpoint, route, or payload changes.
