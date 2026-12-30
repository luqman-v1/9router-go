package chat

import (
	"errors"
	"fmt"
	"net/http"

	"9router/proxy/internal/customjson"
	"9router/proxy/internal/proxy/executor"
)

// isCustomJSONConn reports whether a connection targets a custom JSON node
// (upstream decolua/9router#4929). Its endpoint is a business API whose call
// may have side effects, so one attempt is final: no account rotation, no
// combo fallback, and no zero-content probe that would replay an empty answer
// elsewhere.
func isCustomJSONConn(connData *ConnectionData) bool {
	return connData != nil && customjson.IsConnection(connData.ProviderSpecificData)
}

func customJSONKeyOptional(connData *ConnectionData) bool {
	if !isCustomJSONConn(connData) {
		return false
	}
	cfg, _, err := customjson.FromConnection(connData.ProviderSpecificData)
	return err == nil && cfg.AuthType == customjson.AuthNone
}

func executorFor(provider string, connData *ConnectionData) executor.Executor {
	if isCustomJSONConn(connData) {
		return executor.ForwardCustomJSON
	}
	return executor.Get(provider)
}

func customJSONTerminalError(err error) *upstreamError {
	var ue *upstreamError
	if errors.As(err, &ue) && ue != nil {
		return ue
	}
	return &upstreamError{StatusCode: http.StatusBadGateway, Body: upstreamErrorBody(fmt.Sprintf("upstream error: %v", err))}
}
