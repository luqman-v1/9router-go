### fix(db): add PostgreSQL plan and audit history indexes

- PostgreSQL gains the `plans(tenant_id)` index and the audit `tenant/action/time` plus `chain_id/chain_seq` indexes SQLite already had.
- Existing audit timestamp indexes are kept so retention and dashboard reads are unaffected.
- Verified with a plan/audit index-parity regression test and the full database suite.