# 2159 — feat(azure): route requests to configured deployment pools

Upstream parity: decolua/9router `0641ab75` (v0.5.128).

- `internal/providers/azure_deployment.go`: ParseAzureDeploymentNames and
  GetAzureDeploymentPool — a connection with `deploymentMode: "pool"` owns the
  deployments named in `providerSpecificData.enabledModels`.
- Connection routing (`filterAzureDeploymentPools`): a pooled model selects the
  connection whose pool contains it; a legacy fixed-deployment connection stays
  eligible unless some pool owns the model; a model no pool declares keeps
  every connection (upstream getProviderCredentials filter).
- Executor (`ForwardAzure`): a pool-mode connection routes the request to the
  deployment the model names; the connection's azureEndpoint overrides the env
  endpoint so each pool reaches its own resource.
- `/v1/models`: pool deployment names are published as the connection's model
  ids (`azure/<deployment>`).
- Dashboard: AddConnectionModal gains Deployment Routing (Single deployment /
  Deployment pool) and a comma-separated Deployment Names field; pool mode
  saves `deploymentMode` + `enabledModels` instead of `deployment`.
