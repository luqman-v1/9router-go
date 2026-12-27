### CI

- pg-smoke's differential `-run` alternation names `TestPGJSONSetProductionShapes` and `TestTeamCRUDRunsOnBothEngines` — two integration-tagged differentials that previously ran in no CI job (third recurrence of the #2096/#2097 class).
- New guard `TestPgSmokeCoversEveryIntegrationTest` (unit job) enforces the exhaustiveness rule: every integration-tagged test in internal/db and internal/dbmigrate must be named by the pg-smoke alternation.
