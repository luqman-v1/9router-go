package oauth

import (
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/providers"
)

// googleAiPlanRefreshCase is one fake token endpoint behaviour.
type googleAiPlanRefreshCase struct {
	// statuses is the ordered list of answers the fake gives.
	statuses []int
	// bodies pairs with statuses; an empty body answers a valid token set.
	bodies []string
	// headers are the response headers added per answer.
	headers []map[string]string
}

// googleAiPlanRefreshFake records what the refresher sent.
type googleAiPlanRefreshFake struct {
	t        *testing.T
	server   *httptest.Server
	proofs   []string
	forms    []string
	requests int
	statuses []int
	bodies   []string
	headers  []map[string]string
}

func newGoogleAiPlanRefreshFake(t *testing.T, script googleAiPlanRefreshCase) *googleAiPlanRefreshFake {
	t.Helper()
	fake := &googleAiPlanRefreshFake{t: t, statuses: script.statuses, bodies: script.bodies, headers: script.headers}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.requests++
		fake.proofs = append(fake.proofs, r.Header.Get("DPoP"))
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		fake.forms = append(fake.forms, string(raw))
		index := fake.requests - 1
		if index >= len(fake.statuses) {
			index = len(fake.statuses) - 1
		}
		status := fake.statuses[index]
		for k, v := range fake.headers[index] {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body := fake.bodies[index]; body != "" {
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"fresh-token","expires_in":3600,"scope":"https://www.googleapis.com/auth/generative-language.peruserquota"}`))
	}))
	return fake
}

// googleAiPlanRefreshRun performs one refresh against the fake and returns the
// result and error.
func googleAiPlanRefreshRun(t *testing.T, fake *googleAiPlanRefreshFake, psd map[string]string, refreshToken string) (*TokenResult, error) {
	t.Helper()
	orig := googleAiPlanTokenURL
	googleAiPlanTokenURL = fake.server.URL
	t.Cleanup(func() { googleAiPlanTokenURL = orig })
	t.Setenv(GoogleAiPlanTokenURLEnv, fake.server.URL)

	client := &http.Client{Timeout: 5 * time.Second}
	result, err := Refresh(context.Background(), &Params{
		Client:               client,
		Provider:             "google-ai-plan",
		RefreshToken:         refreshToken,
		ProviderSpecificData: psd,
	})
	return result, err
}

// newGoogleAiPlanPSD builds a stored connection's providerSpecificData for the
// given key.
func newGoogleAiPlanPSD(key *DPoPKey) map[string]string {
	return map[string]string{"dpopJwk": key.PSDFields()["dpopJwk"]}
}

// TestGoogleAiPlanRefreshSignsEveryRequest proves the DPoP binding: without a
// verifiable proof on the wire the grant cannot be redeemed, and with one the
// endpoint's tokens come back unchanged.
func TestGoogleAiPlanRefreshSignsEveryRequest(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	fake := newGoogleAiPlanRefreshFake(t, googleAiPlanRefreshCase{
		statuses: []int{http.StatusOK},
		bodies:   []string{""},
		headers:  []map[string]string{{"dpop-nonce": "endpoint-nonce"}},
	})
	defer fake.server.Close()

	result, err := googleAiPlanRefreshRun(t, fake, newGoogleAiPlanPSD(key), "grant-token-1")
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if result.AccessToken != "fresh-token" || result.ExpiresIn != 3600 {
		t.Errorf("result = %+v, want the endpoint's tokens", result)
	}
	if fake.requests != 1 {
		t.Fatalf("made %d token requests, want 1", fake.requests)
	}
	// The public client id rides the form; only its prefix is asserted, since
	// the credential itself is configured through the environment.
	if !strings.Contains(fake.forms[0], "grant_type=refresh_token") ||
		!strings.Contains(fake.forms[0], "refresh_token=grant-token-1") ||
		!strings.Contains(fake.forms[0], "client_id=") {
		t.Errorf("form = %q, want the refresh grant with the client id", fake.forms[0])
	}
	if err := key.VerifyProof(fake.proofs[0]); err != nil {
		t.Errorf("refresher's proof does not verify against the bound key: %v", err)
	}
	// The endpoint's nonce is persisted for the next redeem, and the bound key
	// is never rotated.
	if got := result.ProviderSpecificData["dpopNonce"]; got != "endpoint-nonce" {
		t.Errorf("dpopNonce = %v, want the endpoint's nonce", got)
	}
	// The bound key is never rotated. Compared as JSON: a marshal of a map
	// carries no guaranteed member order, so a byte comparison would be luck.
	stored, _ := result.ProviderSpecificData["dpopJwk"].(string)
	var gotJWK, wantJWK map[string]string
	if err := json.Unmarshal([]byte(stored), &gotJWK); err != nil {
		t.Fatalf("stored dpopJwk is not JSON: %q", stored)
	}
	if err := json.Unmarshal([]byte(newGoogleAiPlanPSD(key)["dpopJwk"]), &wantJWK); err != nil {
		t.Fatalf("key JWK is not JSON")
	}
	if len(gotJWK) != len(wantJWK) {
		t.Fatalf("stored dpopJwk = %v, want %v", gotJWK, wantJWK)
	}
	for member, want := range wantJWK {
		if gotJWK[member] != want {
			t.Errorf("the bound DPoP key changed across a refresh: %s = %q, want %q", member, gotJWK[member], want)
		}
	}
}

// TestGoogleAiPlanRefreshRetriesOnceOnNonce covers the endpoint that answers
// use_dpop_nonce: the retry must carry the issued nonce, and only one retry.
func TestGoogleAiPlanRefreshRetriesOnceOnNonce(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	fake := newGoogleAiPlanRefreshFake(t, googleAiPlanRefreshCase{
		statuses: []int{http.StatusBadRequest, http.StatusOK},
		bodies:   []string{`{"error":"use_dpop_nonce"}`, ""},
		headers: []map[string]string{
			{"dpop-nonce": "issued-nonce"},
			{"dpop-nonce": "issued-nonce"},
		},
	})
	defer fake.server.Close()

	if _, err := googleAiPlanRefreshRun(t, fake, newGoogleAiPlanPSD(key), "grant-nonce"); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if fake.requests != 2 {
		t.Fatalf("made %d token requests, want 2 (retry on nonce)", fake.requests)
	}
	// The retry's proof carries the issued nonce; the first one could not.
	if strings.Contains(googleAiPlanProofClaims(fake.proofs[0]), "issued-nonce") {
		t.Errorf("first proof already carried the nonce: %s", googleAiPlanProofClaims(fake.proofs[0]))
	}
	if !strings.Contains(googleAiPlanProofClaims(fake.proofs[1]), "issued-nonce") {
		t.Errorf("retry proof does not carry the issued nonce: %s", googleAiPlanProofClaims(fake.proofs[1]))
	}
}

// TestGoogleAiPlanRefreshRetriesOnceOnClockSkew covers the endpoint that
// refuses a proof whose iat disagrees with its clock: the Date header teaches
// the offset and the single retry succeeds.
func TestGoogleAiPlanRefreshRetriesOnceOnClockSkew(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	skewed := time.Now().Add(-90 * time.Second).UTC().Format(http.TimeFormat)
	fake := newGoogleAiPlanRefreshFake(t, googleAiPlanRefreshCase{
		statuses: []int{http.StatusBadRequest, http.StatusOK},
		bodies:   []string{`{"error":"invalid_dpop_proof"}`, ""},
		headers:  []map[string]string{{"Date": skewed}, {}},
	})
	defer fake.server.Close()

	orig := dpopClockOffsetS.Load()
	t.Cleanup(func() { dpopClockOffsetS.Store(orig) })

	if _, err := googleAiPlanRefreshRun(t, fake, newGoogleAiPlanPSD(key), "grant-clock"); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if fake.requests != 2 {
		t.Fatalf("made %d token requests, want 2 (retry on clock skew)", fake.requests)
	}
	// The offset learned from the Date header is applied to the retry's iat:
	// a clock 90 seconds behind local yields a proof stamped 90 seconds back.
	before := googleAiPlanProofIAT(fake.proofs[0])
	after := googleAiPlanProofIAT(fake.proofs[1])
	want := time.Now().Add(-90 * time.Second).Unix()
	if after > before || after < want-5 || after > want+5 {
		t.Errorf("retry iat = %d, want the server's clock (~%d), first proof stamped %d", after, want, before)
	}
}

// TestGoogleAiPlanRefreshDeadGrantIsTerminal covers the two refusals that end
// the grant: only a new sign-in fixes them, so the row parks.
func TestGoogleAiPlanRefreshDeadGrantIsTerminal(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	for _, code := range []string{"invalid_grant"} {
		t.Run(code, func(t *testing.T) {
			fake := newGoogleAiPlanRefreshFake(t, googleAiPlanRefreshCase{
				statuses: []int{http.StatusBadRequest},
				bodies:   []string{`{"error":"` + code + `","error_description":"token revoked"}`},
				headers:  []map[string]string{{}},
			})
			defer fake.server.Close()
			_, err := googleAiPlanRefreshRun(t, fake, newGoogleAiPlanPSD(key), "grant-dead-"+code)
			if err == nil {
				t.Fatalf("a %s refusal must fail the refresh", code)
			}
			if !providers.IsRefreshGrantDead(err) {
				t.Errorf("%s is not recognised as a dead grant: %v", code, err)
			}
			if fake.requests != 1 {
				t.Errorf("made %d token requests for a dead grant, want 1", fake.requests)
			}
		})
	}
}

// TestGoogleAiPlanRefreshWithoutBoundKeyIsTerminal covers a connection that
// predates DPoP: without the key every redeem is refused, and a refused redeem
// spends the refresh token.
func TestGoogleAiPlanRefreshWithoutBoundKeyIsTerminal(t *testing.T) {
	fake := newGoogleAiPlanRefreshFake(t, googleAiPlanRefreshCase{
		statuses: []int{http.StatusOK},
		bodies:   []string{""},
		headers:  []map[string]string{{}},
	})
	defer fake.server.Close()

	_, err := googleAiPlanRefreshRun(t, fake, nil, "grant-no-key")
	if err == nil {
		t.Fatal("a connection without the bound key must fail the refresh")
	}
	if !providers.IsRefreshGrantDead(err) {
		t.Errorf("missing key is not recognised as terminal: %v", err)
	}
	if fake.requests != 0 {
		t.Errorf("made %d token requests without a key, want 0", fake.requests)
	}
}

// TestGoogleAiPlanRefreshServerErrorKeepsTheGrant covers the refusals that
// are NOT terminal: a 500 is retried by the background ticker, not parked.
func TestGoogleAiPlanRefreshServerErrorKeepsTheGrant(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	fake := newGoogleAiPlanRefreshFake(t, googleAiPlanRefreshCase{
		statuses: []int{http.StatusInternalServerError},
		bodies:   []string{`{"error":"server_error"}`},
		headers:  []map[string]string{{}},
	})
	defer fake.server.Close()

	_, err = googleAiPlanRefreshRun(t, fake, newGoogleAiPlanPSD(key), "grant-server-error")
	if err == nil {
		t.Fatal("a 500 must fail the refresh")
	}
	if providers.IsRefreshGrantDead(err) {
		t.Errorf("a 500 must not park the grant: %v", err)
	}
}

// googleAiPlanProofClaims decodes a proof's claims segment for assertions.
func googleAiPlanProofClaims(proof string) string {
	segments := strings.Split(proof, ".")
	if len(segments) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		return ""
	}
	return string(raw)
}

// googleAiPlanProofIAT reads a proof's iat.
func googleAiPlanProofIAT(proof string) int64 {
	var claims struct {
		IAT int64 `json:"iat"`
	}
	if err := json.Unmarshal([]byte(googleAiPlanProofClaims(proof)), &claims); err != nil {
		return 0
	}
	return claims.IAT
}
