package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

func qoderPayloadString(payload map[string]any, key string) string {
	s, _ := payload[key].(string)
	return s
}

func qoderSleep(ctx context.Context, ms int) error {
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func qoderEndpoint(req *Request) string {
	if req != nil && req.Config != nil && strings.TrimSpace(req.Config.BaseURL) != "" {
		return strings.TrimSpace(req.Config.BaseURL)
	}
	return ""
}

func qoderRegionForEndpoint(endpoint string) QoderRegion {
	if strings.Contains(endpoint, "qoder.com.cn") {
		return QoderRegionCN
	}
	return QoderRegionIntl
}

func qoderChatURL(endpoint string, region QoderRegion, token string) string {
	if endpoint == "" {
		endpoint = "https://" + qoderInferenceHost(region, token) + "/algo" + QoderChatSigPath
	}
	return endpoint + "?FetchKeys=llm_model_result&AgentId=agent_common&Encode=1"
}

func qoderInferenceHost(region QoderRegion, token string) string {
	if region == QoderRegionCN {
		return "gateway.qoder.com.cn"
	}
	if strings.HasPrefix(token, qoderJobTokenPrefix) {
		return "api2.qoder.sh"
	}
	return "api3.qoder.sh"
}

// qoderRejectMissingIdentity names the two credential problems that used to
// surface as an opaque signing failure inside buildQoderCosyHeaders, and which
// upstream answers with a clean 401 so the dashboard nudges a re-auth instead
// of bubbling a 500.
func qoderRejectMissingIdentity(creds QoderCosyCreds) error {
	if creds.UserID == "" {
		return &proxy.UpstreamError{
			StatusCode: http.StatusUnauthorized,
			Body:       qoderErrorBody("qoder credential is missing userId; reconnect the account", http.StatusUnauthorized),
		}
	}
	if creds.AuthToken == "" {
		return &proxy.UpstreamError{
			StatusCode: http.StatusUnauthorized,
			Body:       qoderErrorBody("qoder credential is missing accessToken; reconnect the account", http.StatusUnauthorized),
		}
	}
	return nil
}

func qoderPrepareCredential(ctx context.Context, creds QoderCosyCreds, do QoderDoer, region QoderRegion) (QoderCosyCreds, error) {
	if !IsQoderPAT(creds.AuthToken) {
		if err := qoderRejectMissingIdentity(creds); err != nil {
			return creds, err
		}
	}
	creds, err := qoderResolveCredential(ctx, do, creds, region)
	if err != nil {
		return creds, err
	}
	if err := qoderRejectMissingIdentity(creds); err != nil {
		return creds, err
	}
	return creds, nil
}

func qoderResolveCredential(ctx context.Context, do QoderDoer, creds QoderCosyCreds, region QoderRegion) (QoderCosyCreds, error) {
	if !IsQoderPAT(creds.AuthToken) {
		return creds, nil
	}
	endpoints := QoderEndpointsFor(qoderProviderIDForRegion(region))
	token, err := ExchangeQoderJobToken(ctx, do, endpoints.JobTokenExchangeURL, creds.AuthToken)
	if err != nil {
		return creds, &proxy.UpstreamError{
			StatusCode: http.StatusUnauthorized,
			Body:       qoderErrorBody(fmt.Sprintf("qoder PAT exchange failed: %v", err), http.StatusUnauthorized),
		}
	}
	creds.AuthToken = token
	if creds.UserID == "" {
		creds.UserID = FetchQoderUserID(ctx, do, endpoints.UserInfoURL, token)
	}
	return creds, nil
}

func qoderHTTPDoer(client *http.Client) QoderDoer {
	if client == nil {
		client = http.DefaultClient
	}
	return func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
		ctx, cancel := context.WithTimeout(ctx, qoderCatalogTimeout)
		defer cancel()
		resp, err := proxy.DoRequest(ctx, client, method, rawURL, headers, body)
		if err != nil {
			return 0, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		out, readErr := io.ReadAll(io.LimitReader(resp.Body, qoderMaxCatalogBytes))
		if readErr != nil {
			return resp.StatusCode, nil, readErr
		}
		return resp.StatusCode, out, nil
	}
}

func qoderBuildRequest(ctx context.Context, do QoderDoer, req *Request, creds QoderCosyCreds, region QoderRegion) (qoderBuiltChat, error) {
	modelKey, err := qoderRequestModelKey(req.Body)
	if err != nil {
		return qoderBuiltChat{}, err
	}
	modelConfig, err := qoderModelConfig(ctx, do, creds, region, modelKey)
	if err != nil {
		return qoderBuiltChat{}, err
	}
	return buildQoderChatRequestWithAttachments(ctx, req.Body, modelConfig, creds, time.Now().UnixMilli(), region, req.Client, nil)
}

func qoderRequestModelKey(body []byte) (string, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return "", fmt.Errorf("qoder: parse request body: %w", err)
	}
	model, _ := request["model"].(string)
	if key := qoderModelKey(model); key != "" {
		return key, nil
	}
	return "", fmt.Errorf("qoder: request carries no model")
}

func qoderApplyChatHeaders(headers map[string]string, built qoderBuiltChat) {
	headers["Content-Type"] = "application/json"
	headers["Accept"] = "text/event-stream"
	headers["Cache-Control"] = "no-cache"
	headers["User-Agent"] = providers.QoderUserAgent()
	headers["X-Model-Key"] = built.QoderKey
	headers["X-Model-Source"] = qoderModelSource(built)
	headers["Accept-Encoding"] = "identity"
}

func qoderModelSource(built qoderBuiltChat) string {
	if source, ok := built.ModelConfig["source"].(string); ok && source != "" {
		return source
	}
	return "system"
}

// maxQoderSSEBytes caps the buffered read. Qoder answers from an SSE endpoint
// whatever `stream` says, so a non-streaming request still has to hold the
// stream in memory; the cap keeps a slow or endless upstream from growing the
// heap without bound, matching the codex non-streaming path.
const maxQoderSSEBytes = 10 << 20

// qoderNonStream answers a `stream:false` request. jsonResponse already folds
// an event stream into one chat.completion; the step before it exists because
// Qoder reports failures *inside* that stream, and folding alone would turn a
// real upstream error into a successful empty completion (issue #41).
func qoderNonStream(w http.ResponseWriter, req *Request, upstream io.Reader) error {
	body, err := io.ReadAll(io.LimitReader(upstream, maxQoderSSEBytes))
	if err != nil {
		return fmt.Errorf("ForwardQoder read response: %w", err)
	}
	// The envelope is already unwrapped by this point, so a failure now
	// arrives as an error chunk the rewriter marked.
	if err := qoderRewoundStreamError(body); err != nil {
		return err
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(body), req.TranslateResp, req.ResponseBuf)
}
