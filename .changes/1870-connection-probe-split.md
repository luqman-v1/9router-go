### refactor(dashboard): split the connection probe by config, dispatch and OAuth path

`internal/handlers/dashboard/connection_probe.go` was 1073 LOC carrying three
layers that only meet through `probeOutcome`. Split along them:

- `connection_probe.go` (424) — the endpoint and the direct probes:
  `HandleTestConnection`, `parseConnectionProbeData`, `testSingleConnection`,
  `probeHTTPClient`, `probeUpstreamURL`, `probeProxyURL`,
  `probeAPIKeyConnection`, `probeCompatibleConnection`,
  `anthropicProbeMessagesURL`, `probeProviderErrorMessage`,
  `persistProbeResult`.
- `connection_probe_config.go` (303) — the data: probe timeouts and URLs, the
  `connectionProbeDo` seam, `connectionProbeData`/`probeOutcome`, and the
  `oauthProbeConfigs` table.
- `connection_probe_oauth.go` (393) — the OAuth family: `probeOAuthConnection`,
  `probeOAuthEndpoint`, `probeCline`, `probeFreebuff`, `runOAuthProbe`,
  `classifyOAuthProbe`, `probeCloudCodeAssist`, `refreshConnectionToken`,
  `connectionTokenExpired`.

Also drop `connectionBrowserUA`: a constant with zero references anywhere in
the tree (the comment above it described upstream behaviour, not this code).
The full lint baseline already reported it unused, so carrying it into a new
file would have made it a new finding.

No behavior, status-code, or probe-URL change. Declaration set 28→28 minus
the dead constant. Lint on the moved code required three checked-close fixes
and one De Morgan rewrite in `isClineWorkOSJWT`, both using forms already
present in this package.

Refs #1516
