package executor

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"os"

	"github.com/google/uuid"

	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

// Qoder chat payload — port of open-sse/executors/qoder.js: extractText,
// lastUserText, stableHash, stableChatRecordId, truncate, normalizeMessages,
// normalizeContent, buildQoderRequestBody.
//
// Forwarding the client's OpenAI-shaped body to agent_chat_generation does not
// work: Qoder routes to a node called `agent_router`, that node finds no flow
// for an OpenAI request, and answers
//   400 [FAIL]node:agent_router msg:None flow nodes found for router agent_router
// on every model. The payload below is what the endpoint actually expects.

// qoderDefaultMaxTokens is the ceiling upstream starts from before narrowing
// to the model's own max_output_tokens and the client's request.
const qoderDefaultMaxTokens = 32_768

// qoderSystemRole and qoderDeveloperRole carry system instructions in OpenAI
// requests. Qoder's agent_chat_generation rejects role:developer (400
// invalid_parameter) and ignores top-level system on format=openai models,
// reading system instructions from a leading role:system entry in messages.
const (
	qoderSystemRole    = "system"
	qoderDeveloperRole = "developer"
)

// content-block discriminators (open-sse/translator/schema/blocks.js).
const (
	qoderBlockText     = "text"
	qoderBlockImageURL = "image_url"
	qoderBlockImage    = "image"
	qoderBlockFile     = "file"
	qoderBlockDocument = "document"
)

// qoderFileStub is what a document block becomes. Inlining 30MB of PDF into
// agent_chat_generation is what upstream refuses to do too: Qoder reads
// documents through its own file API.
// to Qoder's OSS endpoint.
func buildQoderChatRequestWithAttachments(ctx context.Context, body []byte, modelConfig map[string]any, creds QoderCosyCreds, now int64, region QoderRegion, client *http.Client, uploadFn qoderUploadFn) (qoderBuiltChat, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return qoderBuiltChat{}, fmt.Errorf("parse body: %w", err)
	}

	model, _ := request["model"].(string)
	// Friendly names resolve here too: qoderModelConfig has already fetched
	// the catalog when one was needed, so its display names (and the static
	// alias table) reduce the wire id to the same raw key the config carries.
	qoderKey := qoderResolveModelKey(creds, region, model)
	if qoderKey == "" {
		return qoderBuiltChat{}, fmt.Errorf("qoder: request carries no model")
	}
	if modelConfig == nil {
		return qoderBuiltChat{}, fmt.Errorf("qoder: model_config for %q not yet known (run a model list fetch or check upstream connectivity)", qoderKey)
	}

	incoming, _ := request["messages"].([]any)
	if ctx == nil {
		ctx = context.Background()
	}
	// A failed rewrite is not fatal: upstream logs and continues, and the
	// request still goes out with whatever was achieved. Say so, though — a
	// silent discard made a lane that never uploaded look like a lane with
	// nothing to upload.
	if _, err := RewriteQoderMessageAttachments(ctx, incoming, creds, region, client, uploadFn); err != nil {
		log.Warn("qoder", "attachment rewrite failed, sending the request as-is", "error", err)
	}
	messages, systemText := qoderNormalizedMessages(incoming)
	systemText = qoderNameAlone(qoderHarnessComma(qoderAsAgentSDK(qoderNeutralKimi(systemText))))
	// Keep systemText in top-level "system" AND prepend a single leading
	// role:system message so format=openai Qoder models (which ignore top-level
	// system and reject role:developer) receive the prompt without double-counting.
	wireMessages := messages
	if systemText != "" {
		wireMessages = make([]any, 0, len(messages)+1)
		wireMessages = append(wireMessages, map[string]any{
			"role":    qoderSystemRole,
			"content": systemText,
		})
		wireMessages = append(wireMessages, messages...)
	}
	tools, _ := request["tools"].([]any)

	maxTokens := qoderResolveMaxTokens(modelConfig, request)
	lastUser := qoderLastUserText(messages)
	sessionID := qoderStableHash("qoder-session", creds.UserID, qoderKey)
	recordID := qoderStableChatRecordId(qoderKey, wireMessages, tools, maxTokens)

	payload := map[string]any{
		"request_id":     uuid.NewString(),
		"request_set_id": recordID,
		"chat_record_id": recordID,
		"session_id":     sessionID,
		// Qoder only ever streams; a non-streaming client request is folded
		// back into one chat.completion after the fact.
		"stream":           true,
		"chat_task":        "FREE_INPUT",
		"is_reply":         true,
		"is_retry":         false,
		"source":           1,
		"version":          "3",
		"session_type":     "qodercli",
		"agent_id":         "agent_common",
		"task_id":          "common",
		"code_language":    "",
		"chat_prompt":      "",
		"image_urls":       nil,
		"aliyun_user_type": "",
		"system":           systemText,
		"messages":         wireMessages,
		"tools":            orEmptySlice(tools),
		"parameters":       map[string]any{"max_tokens": maxTokens},
		"chat_context": map[string]any{
			"chatPrompt": "",
			"imageUrls":  nil,
			"extra": map[string]any{
				"context": []any{},
				"modelConfig": map[string]any{
					"key":          qoderKey,
					"is_reasoning": modelConfig["is_reasoning"] == true,
				},
				"originalContent": lastUser,
			},
			"features": []any{},
			"text":     lastUser,
		},
		"model_config": qoderChatModelConfig(modelConfig),
		"business": map[string]any{
			"product":  "cli",
			"version":  providers.QoderCLIVersion(),
			"type":     "agent",
			"stage":    "start",
			"id":       uuid.NewString(),
			"name":     qoderTruncate(lastUser, 30),
			"begin_at": now,
		},
	}

	if tier := resolveQoderContextTier(modelConfig, systemText, messages, tools, os.Getenv(QoderContextTierEnv)); tier != nil {
		applyQoderContextTier(payload, tier.Tier)
	}

	return qoderBuiltChat{QoderKey: qoderKey, Payload: payload, ModelConfig: modelConfig}, nil
}

// orEmptySlice keeps a nil tools array marshalling as [] rather than null.
func orEmptySlice(items []any) []any {
	if items == nil {
		return []any{}
	}
	return items
}
