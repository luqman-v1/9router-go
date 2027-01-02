### fix(dashboard): enforce configured INITIAL_PASSWORD on password change
- why: changeDashboardPassword accepted an empty string and default 123456 even when INITIAL_PASSWORD was explicitly configured, and compared without constant-time comparison
- what: require non-empty currentPassword matching configured INITIAL_PASSWORD via subtle.ConstantTimeCompare with no default fallback, while keeping unset INITIAL_PASSWORD behavior intact; add TestHandleUpdateSettings_EnforcesConfiguredInitialPassword
- how verified: targeted go test ./internal/handlers/dashboard (pass), Windows and Linux go vet (pass), go test ./internal/changelogfrag/... (pass)
