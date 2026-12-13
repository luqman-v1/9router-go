package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
)

func ForwardAzure(w http.ResponseWriter, req *Request) error {
	fittedBody, toolNameMap := applyToolNameAlias(req)
	if len(toolNameMap) > 0 {
		req.Body = fittedBody
		req.ToolNameMap = mergeToolNameMaps(req.ToolNameMap, toolNameMap)
	}
	var oreq struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(req.Body, &oreq); err != nil {
		log.Warn("executor", "azure unmarshal body", "error", err)
	}
	modelName := oreq.Model
	if modelName == "" {
		modelName = "gpt-4"
	}

	// Endpoint override: the connection's azureEndpoint wins over the env var
	// so a pool deployment reaches its own resource.
	endpoint := strings.TrimSpace(req.Endpoint)
	if endpoint == "" {
		endpoint = os.Getenv("AZURE_ENDPOINT")
	}
	apiVersion := os.Getenv("AZURE_API_VERSION")
	if apiVersion == "" {
		apiVersion = "2024-10-01-preview"
	}
	// Deployment pools (upstream 0641ab75): a pool-mode connection routes the
	// request to the deployment the model names; a legacy fixed connection
	// keeps its configured deployment. A model that reaches here for a pooled
	// connection IS the deployment name.
	deployment := ""
	if mode, _ := req.ConnData["deploymentMode"].(string); mode == "pool" && modelName != "" {
		deployment = modelName
	} else if d, ok := req.ConnData["deployment"].(string); ok && d != "" {
		deployment = d
	}
	if deployment == "" {
		deployment = os.Getenv("AZURE_DEPLOYMENT")
	}
	if deployment == "" {
		deployment = modelName
	}
	if endpoint == "" {
		endpoint = "https://api.openai.com"
	}

	deploymentSeg, segErr := proxy.ModelURLSegment(deployment)
	if segErr != nil {
		return &proxy.UpstreamError{
			StatusCode: http.StatusUnprocessableEntity,
			Body:       jsonErrorBody(segErr.Error(), "invalid_request_error", http.StatusUnprocessableEntity),
			Local:      true,
		}
	}
	baseURL := strings.TrimRight(endpoint, "/")
	url := fmt.Sprintf("%s/openai/deployments/%s/chat/completions?api-version=%s",
		baseURL, deploymentSeg, apiVersion)

	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	r, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(req.Body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("api-key", req.APIKey)
	if req.IsStream {
		r.Header.Set("Accept", "text/event-stream")
	}
	if req.IsStream && r.Header.Get("Accept-Encoding") == "" {
		r.Header.Set("Accept-Encoding", "identity")
	}

	resp, err := req.Client.Do(r)
	if err != nil {
		return fmt.Errorf("upstream request failed: %w", err)
	}
	proxy.UnwrapIdentityGzip(r, resp)
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		errBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
		if readErr != nil {
			return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: []byte("failed to read error body")}
		}
		return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody}
	}

	if req.IsStream {
		return execSSEStream(w, resp.Body, req)
	}
	return jsonResponse(req.Ctx, w, resp.Body, req.TranslateResp, req.ResponseBuf)
}
