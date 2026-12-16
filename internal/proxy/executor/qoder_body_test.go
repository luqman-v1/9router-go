package executor

import (
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/providers"
)

// Issue #121: every Qoder chat request answered
//
//	400 [FAIL]node:agent_router msg:None flow nodes found for router agent_router
//
// because ForwardQoder signed and forwarded the client's OpenAI body verbatim.
// Qoder's agent_chat_generation routes to a node that has no flow for an
// OpenAI request. These tests pin the rewrite that fixes it, and the wire
// details that have to hold or the gateway fails the same way in a new guise:
// the Qoder payload shape, the Encode=1 flag, the header set, and — most
// importantly — that the COSY signature covers the *encoded* bytes.

// qoderSeedCatalog installs a model_config for creds, so a test does not have
// to stand up a model list.
func qoderSeedCatalog(t *testing.T, creds QoderCosyCreds, region QoderRegion, configs map[string]map[string]any) {
	t.Helper()
	qoderCatalogMu.Lock()
	defer qoderCatalogMu.Unlock()
	raw := make(map[string]map[string]any, len(configs))
	for key, config := range configs {
		raw[key] = config
	}
	qoderCatalogs[qoderCatalogKey(creds, region)] = &qoderCatalog{
		rawConfigs: raw,
		names:      qoderCatalogNames(raw),
		expiresAt:  time.Now().Add(time.Hour),
	}
	t.Cleanup(func() {
		qoderCatalogMu.Lock()
		defer qoderCatalogMu.Unlock()
		delete(qoderCatalogs, qoderCatalogKey(creds, region))
	})
}

// qoderRecordingServer captures the outbound request and answers with sse.
type qoderCapture struct {
	Body    []byte
	Query   string
	Headers http.Header
}

func qoderCaptureServer(t *testing.T, sse string) (*httptest.Server, *qoderCapture) {
	t.Helper()
	got := &qoderCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got.Body, got.Query, got.Headers = body, r.URL.RawQuery, r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sse))
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

// qoderDecodeCaptured reverses QoderEncodeBody so a test can assert on the
// payload Qoder actually receives. It is the inverse of the encode step, not a
// reimplementation of the standard alphabet mapping: the substituted bytes are
// mapped back through the same table.
func qoderDecodeCaptured(t *testing.T, encoded []byte) map[string]any {
	t.Helper()
	// Rebuild the inverse substitution table.
	var inverse [128]byte
	for i := range inverse {
		inverse[i] = 0
	}
	for i := range len(qoderStdAlphabet) {
		inverse[qoderCustomAlphabet[i]] = qoderStdAlphabet[i]
	}
	inverse['$'] = '='

	// Undo the character substitution.
	reversed := make([]byte, len(encoded))
	for i, c := range encoded {
		if c < 128 && inverse[c] != 0 {
			reversed[i] = inverse[c]
		} else {
			reversed[i] = c
		}
	}

	// Undo the [tail][mid][head] rotation. Encoding emitted tail, then mid,
	// then head, so decoding reads the head back out of the tail slot first.
	n := len(reversed)
	third := n / 3
	rotated := make([]byte, 0, n)
	rotated = append(rotated, reversed[n-third:]...)
	rotated = append(rotated, reversed[third:n-third]...)
	rotated = append(rotated, reversed[:third]...)

	plain, err := base64.StdEncoding.DecodeString(string(rotated))
	if err != nil {
		t.Fatalf("captured body is not Qoder-encoded: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(plain, &payload); err != nil {
		t.Fatalf("captured body is not JSON: %v\ndecoded: %s", err, plain)
	}
	return payload
}

func qoderFixture(t *testing.T) QoderCosyCreds {
	t.Helper()
	creds := QoderCosyCreds{UserID: "user-1", AuthToken: "auth-token", MachineID: "machine-1"}
	qoderSeedCatalog(t, creds, QoderRegionIntl, map[string]map[string]any{
		"qfmodel": {"key": "qfmodel", "max_input_tokens": 131072.0, "max_output_tokens": 8192.0, "is_reasoning": true},
	})
	return creds
}

// Qoder rejects role:developer (400 invalid_parameter) and ignores top-level
// system on format=openai models, reading system instructions from a leading
// role:system message. Fold system + developer into one combined string placed
// in both top-level system and messages[0], with no raw developer role left.
func TestForwardQoder_HoistsDeveloperIntoSystem(t *testing.T) {
	creds := qoderFixture(t)
	srv, got := qoderCaptureServer(t, qoderSSE(qoderChunk(`{"content":"ok"}`, `"stop"`), "[DONE]"))

	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      t.Context(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey:   creds.AuthToken,
		ConnData: map[string]any{"userId": creds.UserID, "machineId": creds.MachineID},
		Body:     []byte(`{"model":"qd/qfmodel","messages":[{"role":"system","content":"SYS"},{"role":"developer","content":"DEV"},{"role":"user","content":"go"}],"stream":false,"max_tokens":10}`),
	}
	if err := ForwardQoder(rec, req); err != nil {
		t.Fatalf("ForwardQoder: %v", err)
	}
	payload := qoderDecodeCaptured(t, got.Body)
	system, _ := payload["system"].(string)
	if !strings.Contains(system, "SYS") || !strings.Contains(system, "DEV") {
		t.Errorf("system = %q, want both system and developer prompts", system)
	}
	messages, _ := payload["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2 (leading combined system + user)", len(messages))
	}
	first, _ := messages[0].(map[string]any)
	if first["role"] != "system" || first["content"] != system {
		t.Errorf("messages[0] = %v, want role:system matching top-level system %q", first, system)
	}
	for i, msg := range messages {
		m, _ := msg.(map[string]any)
		role, _ := m["role"].(string)
		if role == "developer" {
			t.Errorf("messages[%d] still carries %q role", i, role)
		}
		if i > 0 && role == "system" {
			t.Errorf("messages[%d] carries duplicate %q role", i, role)
		}
	}
}

func TestForwardQoder_SendsQoderPayloadNotOpenAIBody(t *testing.T) {
	creds := qoderFixture(t)
	srv, got := qoderCaptureServer(t, qoderSSE(qoderChunk(`{"content":"pong"}`, `"stop"`), "[DONE]"))

	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      t.Context(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey:   creds.AuthToken,
		ConnData: map[string]any{"userId": creds.UserID, "machineId": creds.MachineID},
		Body:     []byte(`{"model":"qd/qfmodel","messages":[{"role":"user","content":"say pong"}],"stream":false,"max_tokens":10}`),
	}
	if err := ForwardQoder(rec, req); err != nil {
		t.Fatalf("ForwardQoder: %v", err)
	}

	payload := qoderDecodeCaptured(t, got.Body)

	// The client's OpenAI shape must not survive: these are the exact fields
	// that made Qoder route to agent_router.
	for _, absent := range []string{"messages_unknown", "role"} {
		if _, present := payload[absent]; present {
			t.Errorf("payload still carries the client's %q field", absent)
		}
	}
	for key, want := range map[string]any{
		"chat_task":    "FREE_INPUT",
		"session_type": "qodercli",
		"agent_id":     "agent_common",
		"task_id":      "common",
		"source":       1.0,
		"version":      "3",
		"is_reply":     true,
		"is_retry":     false,
		// Qoder only ever streams upstream; the non-streaming case is folded
		// back into one chat.completion afterwards.
		"stream": true,
	} {
		if payload[key] != want {
			t.Errorf("payload[%q] = %v, want %v", key, payload[key], want)
		}
	}

	for _, key := range []string{"request_id", "request_set_id", "chat_record_id", "session_id", "system", "messages", "tools", "parameters", "chat_context", "model_config", "business"} {
		if _, present := payload[key]; !present {
			t.Errorf("payload is missing %q, which Qoder's router requires", key)
		}
	}

	// model_config must be the catalogue entry, not a guess.
	modelConfig, _ := payload["model_config"].(map[string]any)
	if modelConfig["key"] != "qfmodel" {
		t.Errorf("model_config.key = %v, want qfmodel", modelConfig["key"])
	}
	parameters, _ := payload["parameters"].(map[string]any)
	if parameters["max_tokens"] != 10.0 {
		t.Errorf("parameters.max_tokens = %v, want 10 (the client asked for 10)", parameters["max_tokens"])
	}
}

// Qoder routes the chat by model_config.source: the catalog's "system" puts
// the request in the managed lane, which answers 10605 (queued, p3) for a
// free model whenever that lane is busy — measured live, the identical
// payload with the field absent (or "user") is served immediately. The echoed
// entry must therefore carry everything EXCEPT source, while X-Model-Source
// keeps reporting the catalog value.
func TestForwardQoder_StripsSourceFromChatModelConfig(t *testing.T) {
	creds := QoderCosyCreds{UserID: "user-1", AuthToken: "auth-token", MachineID: "machine-1"}
	qoderSeedCatalog(t, creds, QoderRegionIntl, map[string]map[string]any{
		"dfmodel": {"key": "dfmodel", "source": "system", "display_name": "DeepSeek-Flash", "is_free": true, "max_input_tokens": 1000000.0, "is_reasoning": true},
	})
	srv, got := qoderCaptureServer(t, qoderSSE(qoderChunk(`{"content":"ok"}`, `"stop"`), "[DONE]"))

	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      t.Context(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey:   creds.AuthToken,
		ConnData: map[string]any{"userId": creds.UserID, "machineId": creds.MachineID},
		Body:     []byte(`{"model":"qd/dfmodel","messages":[{"role":"user","content":"say ok"}]}`),
	}
	if err := ForwardQoder(rec, req); err != nil {
		t.Fatalf("ForwardQoder: %v", err)
	}

	payload := qoderDecodeCaptured(t, got.Body)
	modelConfig, _ := payload["model_config"].(map[string]any)
	if _, present := modelConfig["source"]; present {
		t.Errorf(`model_config still carries "source" — Qoder routes source:"system" into the managed queue lane`)
	}
	if modelConfig["key"] != "dfmodel" || modelConfig["is_free"] != true || modelConfig["max_input_tokens"] != 1000000.0 {
		t.Errorf("model_config lost catalog fields: %v", modelConfig)
	}
	if h := got.Headers.Get("X-Model-Source"); h != "system" {
		t.Errorf("X-Model-Source = %q, want the catalog's source (system)", h)
	}
}

// The identities must be derived, not random: session_id and chat_record_id
// are what let Qoder recognise the same conversation across requests.
func TestForwardQoder_DerivesStableIdentities(t *testing.T) {
	creds := qoderFixture(t)
	body := []byte(`{"model":"qoder/qfmodel","messages":[{"role":"user","content":"say pong"}]}`)

	first := buildQoderPayload(t, creds, body)
	second := buildQoderPayload(t, creds, body)

	if first.SessionID != second.SessionID {
		t.Errorf("session_id is not stable: %q vs %q", first.SessionID, second.SessionID)
	}
	if first.RecordID != second.RecordID {
		t.Errorf("chat_record_id is not stable: %q vs %q", first.RecordID, second.RecordID)
	}
	if first.RequestID == second.RequestID {
		t.Error("request_id must be fresh per request, otherwise Qoder replays the id")
	}

	// A different conversation must not reuse the record id, or the new turn
	// would be appended to the old chat record.
	other := buildQoderPayload(t, creds,
		[]byte(`{"model":"qoder/qfmodel","messages":[{"role":"user","content":"something else"}]}`))
	if other.RecordID == first.RecordID {
		t.Error("chat_record_id must change with the conversation")
	}

	// A different system prompt on the same user turn must not reuse the record id.
	withSysA := buildQoderPayload(t, creds,
		[]byte(`{"model":"qoder/qfmodel","messages":[{"role":"system","content":"persona A"},{"role":"user","content":"say pong"}]}`))
	withSysB := buildQoderPayload(t, creds,
		[]byte(`{"model":"qoder/qfmodel","messages":[{"role":"system","content":"persona B"},{"role":"user","content":"say pong"}]}`))
	if withSysA.RecordID == withSysB.RecordID {
		t.Error("chat_record_id must change with the system prompt")
	}

	// The wire prefix is not part of the key: qoder/x and x are one model.
	if first.QoderKey != "qfmodel" {
		t.Errorf("qoderKey = %q, want qfmodel (the qoder/ prefix must be stripped)", first.QoderKey)
	}
}

// qoderIdentities is the subset of a built payload the identity test asserts on.
type qoderIdentities struct {
	QoderKey  string
	RequestID string
	SessionID string
	RecordID  string
}

func buildQoderPayload(t *testing.T, creds QoderCosyCreds, body []byte) qoderIdentities {
	t.Helper()
	config := qoderCachedModelConfig(creds, QoderRegionIntl, "qfmodel")
	if config == nil {
		t.Fatal("test fixture did not seed model_config for qfmodel")
	}
	built, err := buildQoderChatRequestWithAttachments(context.Background(), body, config, creds, 1700000000000, QoderRegionIntl, nil, nil)
	if err != nil {
		t.Fatalf("buildQoderChatRequest: %v", err)
	}
	return qoderIdentities{
		QoderKey:  built.QoderKey,
		RequestID: built.Payload["request_id"].(string),
		SessionID: built.Payload["session_id"].(string),
		RecordID:  built.Payload["chat_record_id"].(string),
	}
}

// The query string, header set, and sign-over-encoded-bytes order are what
// separate a request Qoder decodes from one it rejects with a signature error.
func TestForwardQoder_SendsEncodeFlagAndRequiredHeaders(t *testing.T) {
	creds := qoderFixture(t)
	srv, got := qoderCaptureServer(t, qoderSSE(qoderChunk(`{"content":"hi"}`, `"stop"`), "[DONE]"))

	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      t.Context(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey:   creds.AuthToken,
		ConnData: map[string]any{"userId": creds.UserID},
		Body:     []byte(`{"model":"qd/qfmodel","messages":[{"role":"user","content":"hi"}]}`),
	}
	if err := ForwardQoder(rec, req); err != nil {
		t.Fatalf("ForwardQoder: %v", err)
	}

	// Without Encode=1 the server never decodes the obfuscated body.
	if !strings.Contains(got.Query, "Encode=1") {
		t.Errorf("query = %q, want it to carry Encode=1 or the server cannot decode the body", got.Query)
	}
	for header, want := range map[string]string{
		"Accept":          "text/event-stream",
		"Cache-Control":   "no-cache",
		"X-Model-Key":     "qfmodel",
		"X-Model-Source":  "system",
		"Accept-Encoding": "identity",
		"Content-Type":    "application/json",
	} {
		if got := got.Headers.Get(header); got != want {
			t.Errorf("header %s = %q, want %q", header, got, want)
		}
	}

	// The signature must cover the encoded bytes actually sent. Signing the
	// plaintext instead is the failure mode this ordering exists to prevent,
	// so pin the hash and the length against the bytes that went on the wire.
	if want := md5Hex(got.Body); got.Headers.Get("Cosy-Bodyhash") != want {
		t.Errorf("Cosy-Bodyhash = %q, want %q (the hash of the encoded bytes sent)", got.Headers.Get("Cosy-Bodyhash"), want)
	}
	if want := strconv.Itoa(len(got.Body)); got.Headers.Get("Cosy-Bodylength") != want {
		t.Errorf("Cosy-Bodylength = %q, want %q", got.Headers.Get("Cosy-Bodylength"), want)
	}
	// The signature is bound to the path the request actually goes to, query
	// string and all.
	target := qoderChatURL(srv.URL, QoderRegionIntl, creds.AuthToken)
	if want := qoderCosySigPath(target); got.Headers.Get("Cosy-Sigpath") != want {
		t.Errorf("Cosy-Sigpath = %q, want %q", got.Headers.Get("Cosy-Sigpath"), want)
	}

	// The plaintext is recoverable only through the inverse transform, which
	// is what makes this an encoding rather than an opaque blob.
	qoderDecodeCaptured(t, got.Body)
}

// A model the account's catalogue does not publish must fail with a message
// naming the model, not reach Qoder as a payload the router cannot match.
func TestForwardQoder_UnknownModelNamesTheModel(t *testing.T) {
	creds := qoderFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/algo/api/v2/model/list" {
			t.Errorf("expected only a catalogue GET, got %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"chat":[{"key":"qfmodel"}]}`)
	}))
	defer srv.Close()
	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:      t.Context(),
		Client:   &http.Client{Transport: rewriteTo(srv.URL)},
		Config:   &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey:   creds.AuthToken,
		ConnData: map[string]any{"userId": creds.UserID},
		Body:     []byte(`{"model":"qd/not-a-real-model","messages":[{"role":"user","content":"hi"}]}`),
	}
	err := ForwardQoder(rec, req)
	if err == nil {
		t.Fatal("expected an error for a model the catalogue does not publish")
	}
	if !strings.Contains(err.Error(), "not-a-real-model") {
		t.Errorf("error %q must name the model so the caller can see which one failed", err)
	}
}

// A connection that never stored a user id cannot sign, and used to surface as
// an opaque 500 from inside the signer.
func TestForwardQoder_MissingUserIDIsA401NamingTheFix(t *testing.T) {
	srv, _ := qoderCaptureServer(t, qoderSSE("[DONE]"))
	rec := httptest.NewRecorder()
	err := ForwardQoder(rec, &Request{
		Ctx:      t.Context(),
		Client:   srv.Client(),
		Config:   &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey:   "auth-token",
		ConnData: map[string]any{},
		Body:     []byte(`{"model":"qd/qfmodel","messages":[{"role":"user","content":"hi"}]}`),
	})
	if err == nil {
		t.Fatal("expected an error when the connection has no user id")
	}
	if !strings.Contains(err.Error(), "userId") {
		t.Errorf("error %q must say the userId is missing", err)
	}
}

// Issue #1423: /algo/api/v2/image/upload signs over the ASCII decimal multipart
// byte length while Cosy-Bodyhash/Bodylength still describe the binary body.
func TestBuildQoderCosyHeaders_SignatureBodyKeepsBodyIntegrityHeaders(t *testing.T) {
	body := []byte("binary multipart body")
	sigBody := []byte(strconv.Itoa(len(body)))
	creds := QoderCosyCreds{UserID: "user-1", AuthToken: "jt-abc"}
	url := "https://api2.qoder.sh/algo/api/v2/image/upload?request_id=abc"

	base, err := buildQoderCosyHeaders(body, url, creds)
	if err != nil {
		t.Fatalf("base build: %v", err)
	}
	signed, err := buildQoderCosyHeaders(body, url, creds, sigBody)
	if err != nil {
		t.Fatalf("signed build: %v", err)
	}
	if signed["Cosy-Bodyhash"] != base["Cosy-Bodyhash"] {
		t.Errorf("Cosy-Bodyhash changed: %q vs %q", signed["Cosy-Bodyhash"], base["Cosy-Bodyhash"])
	}
	if signed["Cosy-Bodylength"] != base["Cosy-Bodylength"] {
		t.Errorf("Cosy-Bodylength changed: %q vs %q", signed["Cosy-Bodylength"], base["Cosy-Bodylength"])
	}
	if signed["Cosy-Bodyhash"] != md5Hex(body) {
		t.Errorf("Cosy-Bodyhash = %q, want %q", signed["Cosy-Bodyhash"], md5Hex(body))
	}
	if signed["Cosy-Bodylength"] != fmt.Sprintf("%d", len(body)) {
		t.Errorf("Cosy-Bodylength = %q, want %d", signed["Cosy-Bodylength"], len(body))
	}

	// The Authorization signature must be computed over signatureBody, not
	// over body: this is what keeps the body-integrity headers (hash/length)
	// describing the binary body while the signature covers the ASCII length.
	headers := make(http.Header)
	for k, v := range signed {
		headers.Set(k, v)
	}
	parts := strings.Split(headers.Get("Authorization"), ".")
	if len(parts) != 3 {
		t.Fatalf("malformed Authorization header: %q", headers.Get("Authorization"))
	}
	payloadB64 := parts[1]
	cosyKey := headers.Get("Cosy-Key")
	cosyDate := headers.Get("Cosy-Date")
	cosySigPath := headers.Get("Cosy-Sigpath")
	expectedSig := md5Hex([]byte(fmt.Sprintf("%s\n%s\n%s\n%s\n%s", payloadB64, cosyKey, cosyDate, string(sigBody), cosySigPath)))
	sig := parts[2]
	if sig != expectedSig {
		t.Errorf("Authorization signature = %q, want %q (signature over signatureBody)", sig, expectedSig)
	}
	sigOverBody := md5Hex([]byte(fmt.Sprintf("%s\n%s\n%s\n%s\n%s", payloadB64, cosyKey, cosyDate, string(body), cosySigPath)))
	if sig == sigOverBody {
		t.Errorf("signature should differ from signature over body")
	}
}
