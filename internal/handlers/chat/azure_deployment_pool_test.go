package chat

import (
	"testing"

	"9router/proxy/internal/models"
)

func TestFilterAzureDeploymentPools(t *testing.T) {
	conn := func(id, data string) *models.ProviderConnection {
		return &models.ProviderConnection{ID: id, Provider: "azure", Data: data}
	}
	legacy := conn("legacy", `{"providerSpecificData":{"deployment":"fixed-deployment"}}`)
	poolA := conn("pool-a", `{"providerSpecificData":{"deploymentMode":"pool","enabledModels":["assistant-a"]}}`)
	poolB := conn("pool-b", `{"providerSpecificData":{"azureEndpoint":"https://example.openai.azure.com/","deploymentMode":"pool","enabledModels":["assistant-b"]}}`)

	tests := []struct {
		name    string
		model   string
		wantIDs []string
	}{
		{"pooled model selects its owner", "assistant-b", []string{"pool-b"}},
		{"fixed-deployment name is unlisted by pools, keeps everything", "fixed-deployment", []string{"legacy", "pool-a", "pool-b"}},
		{"unlisted model keeps every connection", "unlisted-model", []string{"legacy", "pool-a", "pool-b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterAzureDeploymentPools("azure", []*models.ProviderConnection{legacy, poolA, poolB}, tt.model)
			ids := make([]string, 0, len(got))
			for _, c := range got {
				ids = append(ids, c.ID)
			}
			if len(ids) != len(tt.wantIDs) {
				t.Fatalf("filterAzureDeploymentPools(%q) ids = %v, want %v", tt.model, ids, tt.wantIDs)
			}
			for i, want := range tt.wantIDs {
				if ids[i] != want {
					t.Fatalf("filterAzureDeploymentPools(%q) ids = %v, want %v", tt.model, ids, tt.wantIDs)
				}
			}
		})
	}

	// Other providers and modelless requests are untouched.
	if got := filterAzureDeploymentPools("openai", []*models.ProviderConnection{legacy}, "assistant-b"); len(got) != 1 {
		t.Fatalf("non-azure provider was filtered: %v", got)
	}
	if got := filterAzureDeploymentPools("azure", []*models.ProviderConnection{legacy}, ""); len(got) != 1 {
		t.Fatalf("modelless request was filtered: %v", got)
	}
}
