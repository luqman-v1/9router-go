package providers

import (
	"slices"
	"strings"
)

// Azure deployment pools (upstream decolua/9router 0641ab75): a connection can
// declare deploymentMode "pool" with the deployment names it owns in
// providerSpecificData.enabledModels, and /v1/models publishes one id per
// pooled deployment. A request for one of those ids selects the connection
// that owns it; a connection in the legacy fixed mode keeps its own
// providerSpecificData.deployment.

// ParseAzureDeploymentNames normalizes the dashboard's comma-separated
// deployment input: trim, drop empties, dedupe, keep first-seen order.
func ParseAzureDeploymentNames(names string) []string {
	seen := map[string]struct{}{}
	out := []string{}
	for _, name := range strings.Split(names, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// GetAzureDeploymentPool returns the deployment names a pool-mode connection
// owns, or nil when the connection is not a pool.
func GetAzureDeploymentPool(data map[string]any) []string {
	if data == nil {
		return nil
	}
	if mode, _ := data["deploymentMode"].(string); mode != "pool" {
		return nil
	}
	raw, ok := data["enabledModels"].([]any)
	if !ok {
		return nil
	}
	out := []string{}
	for _, v := range raw {
		name, ok := v.(string)
		if !ok {
			continue
		}
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// AzureDeploymentOwnsModel reports whether one connection's providerSpecificData
// selects the requested deployment.
func AzureDeploymentOwnsModel(data map[string]any, model string) bool {
	if data == nil || model == "" {
		return false
	}
	if mode, _ := data["deploymentMode"].(string); mode == "pool" {
		return slices.Contains(GetAzureDeploymentPool(data), model)
	}
	deployment, _ := data["deployment"].(string)
	return deployment == model
}
