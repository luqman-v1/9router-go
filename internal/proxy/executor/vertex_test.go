package executor

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"
)

func testSAJSON(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	sa := map[string]any{
		"type":         "service_account",
		"project_id":   "proj-abc",
		"client_email": "svc@proj-abc.iam.gserviceaccount.com",
		"private_key":  pemText,
	}
	raw, _ := json.Marshal(sa)
	return string(raw)
}

// A service-account key arrives as JSON in the apiKey field, and the lane has to
// recognise it: a raw key goes in the query string while an SA key mints a
// Bearer token, and getting that wrong sends a signed JWT as an API key.
func TestParseVertexServiceAccount(t *testing.T) {
	sa := parseVertexServiceAccount(testSAJSON(t))
	if sa == nil {
		t.Fatal("a valid service-account key was not recognised")
	}
	if sa.ProjectID != "proj-abc" {
		t.Errorf("project = %q, want proj-abc", sa.ProjectID)
	}

	// A plain API key is not JSON at all.
	if got := parseVertexServiceAccount("AIzaSyPlainKey"); got != nil {
		t.Error("a raw API key was taken for a service account")
	}
	// JSON that is not a service account.
	if got := parseVertexServiceAccount(`{"type":"authorized_user"}`); got != nil {
		t.Error("an ADC credential was taken for a service account")
	}
	// An SA key missing a required field is not usable.
	if got := parseVertexServiceAccount(`{"type":"service_account","client_email":"x@y"}`); got != nil {
		t.Error("an incomplete service account was accepted")
	}
}

func TestParseVertexADC(t *testing.T) {
	adc := parseVertexADC(`{"type":"authorized_user","client_id":"cid","client_secret":"cs","refresh_token":"rt","quota_project_id":"p1"}`)
	if adc == nil {
		t.Fatal("an ADC credential was not recognised")
	}
	if adc.QuotaProject != "p1" {
		t.Errorf("quota project = %q, want p1", adc.QuotaProject)
	}
	if got := parseVertexADC(`{"type":"service_account"}`); got != nil {
		t.Error("a service account was taken for an ADC credential")
	}
	if got := parseVertexADC(`{"type":"authorized_user","refresh_token":"rt"}`); got != nil {
		t.Error("an ADC credential without a client_id was accepted")
	}
}

// The assertion is a real RS256 JWT: three dot-separated segments, the claims
// Google requires, and a header naming RS256.
func TestVertexJWTAssertionShape(t *testing.T) {
	sa := parseVertexServiceAccount(testSAJSON(t))
	assertion, err := vertexJWTAssertion(sa)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		t.Fatalf("assertion has %d segments, want 3: %s", len(parts), assertion)
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	if !strings.Contains(string(header), `"RS256"`) {
		t.Errorf("header does not name RS256: %s", header)
	}
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(claims, &parsed); err != nil {
		t.Fatalf("parse claims: %v", err)
	}
	if parsed["iss"] != sa.ClientEmail {
		t.Errorf("iss = %v, want %q", parsed["iss"], sa.ClientEmail)
	}
	if parsed["aud"] != vertexGoogleTokenURL {
		t.Errorf("aud = %v, want %q", parsed["aud"], vertexGoogleTokenURL)
	}
	if parsed["scope"] != vertexCloudScope {
		t.Errorf("scope = %v, want %q", parsed["scope"], vertexCloudScope)
	}
	if _, ok := parsed["exp"]; !ok {
		t.Error("claims carry no exp")
	}
	if _, err := base64.RawURLEncoding.DecodeString(parts[2]); err != nil {
		t.Errorf("signature segment is not valid base64url: %v", err)
	}
}

// A key that arrives with literal backslash-n (a JSON-in-JSON paste) still
// parses: refusing it would fail the one shape most operators paste.
func TestVertexJWTAssertionAcceptsEscapedNewlines(t *testing.T) {
	sa := parseVertexServiceAccount(testSAJSON(t))
	sa.PrivateKey = strings.ReplaceAll(sa.PrivateKey, "\n", `\n`)
	if _, err := vertexJWTAssertion(sa); err != nil {
		t.Errorf("escaped newlines were rejected: %v", err)
	}
}

func TestVertexJWTAssertionRejectsGarbage(t *testing.T) {
	if _, err := vertexJWTAssertion(&vertexServiceAccount{ClientEmail: "x", PrivateKey: "not pem"}); err == nil {
		t.Error("expected an error for a non-PEM key")
	}
}

func TestVertexModelStripsPrefixAndSuffix(t *testing.T) {
	cases := map[string]string{
		"vertex/gemini-4-argon":     "gemini-4-argon",
		"vx/gemini-3.1-pro-preview": "gemini-3.1-pro-preview",
		"gemini-4-argon-thinking":   "gemini-4-argon",
		"gemini-4-argon(high)":      "gemini-4-argon",
	}
	for in, want := range cases {
		if got := vertexModel(in); got != want {
			t.Errorf("vertexModel(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestVertexModelURLDefaultIsV1 pins the default: every connection that never
// set apiVersion must keep reaching the same /v1/ path it always did, or a
// deploy silently moves every Vertex call to a version the project may not
// serve.
func TestVertexModelURLDefaultIsV1(t *testing.T) {
	if vertexDefaultAPIVersion != "v1" {
		t.Fatalf("vertexDefaultAPIVersion = %q, want \"v1\"", vertexDefaultAPIVersion)
	}
	got, err := vertexModelURL(vertexDefaultAPIVersion, "proj-1", "us-central1", "gemini-4-argon", "generateContent", "")
	if err != nil {
		t.Fatalf("vertexModelURL default error = %v", err)
	}
	want := "https://aiplatform.googleapis.com/v1/projects/proj-1/locations/us-central1/publishers/google/models/gemini-4-argon:generateContent"
	if got != want {
		t.Errorf("vertexModelURL default = %q, want %q", got, want)
	}
}

// TestVertexModelURLHonoursV1Beta1 is the opt-in: a connection that sets
// apiVersion reaches the v1beta1 path, which is where Vertex serves Imagen and
// the newer Gemini features.
func TestVertexModelURLHonoursV1Beta1(t *testing.T) {
	got, err := vertexModelURL("v1beta1", "proj-1", "us-central1", "gemini-4-argon", "generateContent", "")
	if err != nil {
		t.Fatalf("vertexModelURL v1beta1 error = %v", err)
	}
	want := "https://aiplatform.googleapis.com/v1beta1/projects/proj-1/locations/us-central1/publishers/google/models/gemini-4-argon:generateContent"
	if got != want {
		t.Errorf("vertexModelURL v1beta1 = %q, want %q", got, want)
	}
}

// TestVertexModelURLProjectLessForm covers the API-key-without-project case:
// no project segment, so the version sits right after the host.
func TestVertexModelURLProjectLessForm(t *testing.T) {
	got, err := vertexModelURL("v1beta1", "", "global", "gemini-4-argon", "generateContent", "")
	if err != nil {
		t.Fatalf("vertexModelURL project-less error = %v", err)
	}
	want := "https://aiplatform.googleapis.com/v1beta1/publishers/google/models/gemini-4-argon:generateContent"
	if got != want {
		t.Errorf("vertexModelURL project-less = %q, want %q", got, want)
	}
}

// TestVertexModelURLStreamSuffix: the streaming query rides at the end, after
// the action, in both forms.
func TestVertexModelURLStreamSuffix(t *testing.T) {
	scoped, err := vertexModelURL("v1", "proj-1", "us-central1", "gemini-4-argon", "streamGenerateContent", "?alt=sse")
	if err != nil {
		t.Fatalf("vertexModelURL scoped stream error = %v", err)
	}
	if !strings.HasSuffix(scoped, ":streamGenerateContent?alt=sse") {
		t.Errorf("scoped stream URL = %q, want the action then the sse suffix", scoped)
	}
	projectLess, err := vertexModelURL("v1", "", "global", "gemini-4-argon", "streamGenerateContent", "?alt=sse")
	if err != nil {
		t.Fatalf("vertexModelURL project-less stream error = %v", err)
	}
	if !strings.HasSuffix(projectLess, ":streamGenerateContent?alt=sse") {
		t.Errorf("project-less stream URL = %q, want the action then the sse suffix", projectLess)
	}
}

// TestVertexModelURLEscapesModelAsOneSegment pins the boundary: a model id
// carrying "/", "?" or ":" must stay inside the models segment instead of
// adding path segments, opening a query or ending the model early.
func TestVertexModelURLEscapesModelAsOneSegment(t *testing.T) {
	got, err := vertexModelURL("v1", "proj-1", "us-central1", "meta-llama/llama-3.1-70b:free", "generateContent", "")
	if err != nil {
		t.Fatalf("vertexModelURL escaped error = %v", err)
	}
	want := "https://aiplatform.googleapis.com/v1/projects/proj-1/locations/us-central1/publishers/google/models/meta-llama%2Fllama-3.1-70b:free:generateContent"
	if got != want {
		t.Errorf("vertexModelURL escaped = %q, want %q", got, want)
	}
}

// TestVertexModelURLRefusesDotSegments: "." and ".." survive escaping and
// normalization moves them, so the URL would name another resource.
func TestVertexModelURLRefusesDotSegments(t *testing.T) {
	for _, model := range []string{"", ".", ".."} {
		if _, err := vertexModelURL("v1", "proj-1", "us-central1", model, "generateContent", ""); err == nil {
			t.Errorf("vertexModelURL(%q) = nil error, want refusal", model)
		}
	}
}

// TestReadVertexConnectionSettingsDefaultsToV1 pins the safe default: a
// connection that never set vertexApiVersion keeps reaching /v1/, so no
// existing credential changes where it sends traffic.
func TestReadVertexConnectionSettingsDefaultsToV1(t *testing.T) {
	cases := []struct {
		name  string
		input map[string]any
	}{
		{"nil ConnData", nil},
		{"empty ConnData", map[string]any{}},
		{"unset version", map[string]any{"projectId": "proj-1", "location": "us-central1"}},
		{"blank version", map[string]any{"vertexApiVersion": "   "}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := readVertexConnectionSettings(tt.input)
			if got.APIVersion != "v1" {
				t.Errorf("APIVersion = %q, want \"v1\"", got.APIVersion)
			}
		})
	}
}

// TestReadVertexConnectionSettingsHonoursTheOverride is the opt-in: an
// operator can move a connection to v1beta1 for the surfaces Vertex only
// serves there.
func TestReadVertexConnectionSettingsHonoursTheOverride(t *testing.T) {
	got := readVertexConnectionSettings(map[string]any{
		"projectId":        "proj-1",
		"location":         "us-east1",
		"vertexApiVersion": "v1beta1",
	})
	if got.APIVersion != "v1beta1" {
		t.Errorf("APIVersion = %q, want \"v1beta1\"", got.APIVersion)
	}
	if got.ProjectID != "proj-1" || got.Location != "us-east1" {
		t.Errorf("ProjectID = %q, Location = %q; want proj-1 / us-east1", got.ProjectID, got.Location)
	}
}
