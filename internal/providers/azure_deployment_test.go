package providers

import (
	"reflect"
	"testing"
)

func TestParseAzureDeploymentNames(t *testing.T) {
	got := ParseAzureDeploymentNames(" assistant-a , assistant-b, assistant-a, ")
	want := []string{"assistant-a", "assistant-b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseAzureDeploymentNames = %v, want %v", got, want)
	}
	if got := ParseAzureDeploymentNames(" , ,"); len(got) != 0 {
		t.Fatalf("empty input produced %v", got)
	}
}

func TestGetAzureDeploymentPool(t *testing.T) {
	pool := GetAzureDeploymentPool(map[string]any{
		"deploymentMode": "pool",
		"enabledModels":  []any{"assistant-a", "  ", "assistant-b", 42},
	})
	want := []string{"assistant-a", "assistant-b"}
	if !reflect.DeepEqual(pool, want) {
		t.Fatalf("GetAzureDeploymentPool = %v, want %v", pool, want)
	}
	if GetAzureDeploymentPool(map[string]any{"deploymentMode": "fixed"}) != nil {
		t.Fatal("fixed mode returned a pool")
	}
	if GetAzureDeploymentPool(nil) != nil {
		t.Fatal("nil data returned a pool")
	}
	if !AzureDeploymentOwnsModel(map[string]any{"deployment": "gpt-4"}, "gpt-4") {
		t.Fatal("fixed deployment did not own its model")
	}
	if AzureDeploymentOwnsModel(map[string]any{"deployment": "gpt-4"}, "other") {
		t.Fatal("fixed deployment claimed a foreign model")
	}
}
