package guardrails

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/jsonfence"
)

// schemaBody is a request carrying response_format json_schema, the shape
// CompileResponseSchemaFromBody probes.
func schemaBody(schema string) []byte {
	return []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":` + schema + `}}}`)
}

const citySchema = `{"type":"object","properties":{"city":{"type":"string"}},"required":["city"],"additionalProperties":false}`

func TestCompileResponseSchemaFromBody(t *testing.T) {
	if rs := CompileResponseSchemaFromBody([]byte(`{"model":"m","messages":[]}`)); rs != nil {
		t.Error("a request without response_format compiled a schema")
	}
	if rs := CompileResponseSchemaFromBody(schemaBody(`{"type":"nonsense-but-json"}`)); rs != nil {
		t.Error("a non-schema JSON document compiled")
	}
	// A remote $ref must fail compilation, never dial out mid-request: the
	// compiler is built with no loaders, so an unresolvable reference fails
	// closed into "no validation".
	remote := schemaBody(`{"$ref":"https://evil.example/schema.json"}`)
	if rs := CompileResponseSchemaFromBody(remote); rs != nil {
		t.Error("a remote-$ref schema compiled; the compiler must register no loaders")
	}
	if rs := CompileResponseSchemaFromBody(schemaBody(citySchema)); rs == nil {
		t.Fatal("a well-formed schema did not compile")
	}
}

// TestApplyBufferedSchemaFlagsWithoutPolicy pins the default posture: the
// schema is armed by the request alone, so an install with no policy still
// gets the verdict — as a flag, never a refusal.
func TestApplyBufferedSchemaFlagsWithoutPolicy(t *testing.T) {
	var audited []Decision
	rs := CompileResponseSchemaFromBody(schemaBody(citySchema))
	rs.Audit = func(d Decision, _ Target) { audited = append(audited, d) }
	ctx := WithResponseSchema(WithResolveMemo(context.Background()), rs)

	body := []byte(`{"choices":[{"message":{"content":"{\"city\":123}"}}]}`)
	out, err := ApplyBuffered(ctx, body)
	if err != nil {
		t.Fatalf("ApplyBuffered: %v", err)
	}
	if string(out) != string(body) {
		t.Errorf("a flagged answer was rewritten: %s", out)
	}
	if len(audited) != 1 {
		t.Fatalf("audited %d decisions, want the one flag", len(audited))
	}
	if audited[0].Action != ActionLogOnly {
		t.Errorf("action = %s, want log_only", audited[0].Action)
	}
	// The audit trail must describe the violation structurally and never
	// carry the answer it judged.
	for _, f := range audited[0].Findings {
		if f.Detector != "json_schema" {
			t.Errorf("finding detector = %s, want json_schema", f.Detector)
		}
	}
	if marshaled, merr := json.Marshal(audited[0].Findings); merr != nil || strings.Contains(string(marshaled), "city\":123") {
		t.Errorf("findings leaked judged content: %s", marshaled)
	}
}

// TestApplyBufferedSchemaBlockFollowsPolicy pins the action vocabulary: only a
// policy naming the json_schema detector supplies its action to the verdict.
func TestApplyBufferedSchemaBlockFollowsPolicy(t *testing.T) {
	rs := CompileResponseSchemaFromBody(schemaBody(citySchema))
	ctx := WithResponseSchema(context.Background(), rs)

	// A policy over other detectors leaves the schema verdict a flag.
	piiCtx := WithPolicy(ctx, &Policy{Engine: NewEngine([]string{"pii"}, ActionBlock)})
	body := []byte(`{"choices":[{"message":{"content":"{\"city\":123}"}}]}`)
	if _, err := ApplyBuffered(piiCtx, body); err != nil {
		t.Errorf("a pii-only policy escalated a schema violation: %v", err)
	}

	// A policy naming json_schema with block refuses the answer.
	blockCtx := WithPolicy(ctx, &Policy{Engine: NewEngine([]string{"json_schema"}, ActionBlock)})
	out, err := ApplyBuffered(blockCtx, body)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("err = %v, want ErrBlocked", err)
	}
	if out != nil {
		t.Errorf("a blocked body was returned: %s", out)
	}
}

// TestApplyBufferedSchemaPassesConformingAndUntyped pins the no-row path: a
// conforming answer costs nothing, and a body that is not a chat completion is
// not judged as one.
func TestApplyBufferedSchemaPassesConformingAndUntyped(t *testing.T) {
	var audited []Decision
	rs := CompileResponseSchemaFromBody(schemaBody(citySchema))
	rs.Audit = func(d Decision, _ Target) { audited = append(audited, d) }
	ctx := WithResponseSchema(context.Background(), rs)

	conforming := []byte(`{"choices":[{"message":{"content":"{\"city\":\"Paris\"}"}}]}`)
	out, err := ApplyBuffered(ctx, conforming)
	if err != nil || string(out) != string(conforming) {
		t.Fatalf("conforming answer altered: err=%v out=%s", err, out)
	}
	if len(audited) != 0 {
		t.Errorf("conforming answer audited %d decisions", len(audited))
	}

	// An unparseable relay passes with a flag even under a blocking policy —
	// the contract never turns a broken envelope into a guardrail refusal.
	// The policy carries the sink here: a resolved policy owns the audit.
	audited = nil
	blockCtx := WithPolicy(ctx, &Policy{
		Engine: NewEngine([]string{"json_schema"}, ActionBlock),
		Audit:  func(d Decision, _ Target) { audited = append(audited, d) },
	})
	out, err = ApplyBuffered(blockCtx, []byte("gateway relayed prose"))
	if err != nil {
		t.Fatalf("an unparseable body was refused: %v", err)
	}
	if string(out) != "gateway relayed prose" {
		t.Errorf("unparseable body rewritten: %s", out)
	}
	if len(audited) != 1 || audited[0].Action != ActionLogOnly {
		t.Errorf("unparseable body produced %v, want one log_only flag", audited)
	}
}

// TestApplyBufferedSchemaUnwrapsFencedContent pins the fence order: the schema
// judges the document jsonfence will hand the caller, so a fenced conforming
// answer is not flagged.
func TestApplyBufferedSchemaUnwrapsFencedContent(t *testing.T) {
	var audited []Decision
	rs := CompileResponseSchemaFromBody(schemaBody(citySchema))
	rs.Audit = func(d Decision, _ Target) { audited = append(audited, d) }
	ctx := WithResponseSchema(jsonfence.With(context.Background()), rs)

	// The fence is built as a quoted string: a literal backtick run would
	// close the raw string literal around it.
	body := []byte(fmt.Sprintf(`{"choices":[{"message":{"content":%q}}]}`, "```json\n{\"city\":\"Paris\"}\n```"))
	out, err := ApplyBuffered(ctx, body)
	if err != nil {
		t.Fatalf("ApplyBuffered: %v", err)
	}
	if string(out) != string(body) {
		t.Errorf("the check rewrote the body: %s", out)
	}
	if len(audited) != 0 {
		t.Errorf("a fenced conforming answer was flagged: %+v", audited)
	}
}

// TestOutboundSchemaJudgesStreamAtClose pins the streamed half: the verdict is
// audit-only — the wire keeps every frame — and the row lands once the stream
// has ended.
func TestOutboundSchemaJudgesStreamAtClose(t *testing.T) {
	var audited []Decision
	rs := CompileResponseSchemaFromBody(schemaBody(citySchema))
	rs.Audit = func(d Decision, _ Target) { audited = append(audited, d) }

	rec := httptest.NewRecorder()
	out := NewOutboundFor(rec, NewEngine([]string{"pii"}, ActionLogOnly), nil, FormatOpenAI, nil)
	out.schema = rs
	// The content is pre-escaped JSON: chunk() splices it into the frame's
	// own JSON, so the quotes must arrive escaped for the frame to decode.
	// The violation spans the two frames.
	frame1 := chunk(`{\"cit`)
	frame2 := chunk(`y\":123}`)
	for _, f := range []string{frame1, frame2} {
		if _, err := out.Write([]byte(f)); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	out.Close()

	if len(audited) != 1 {
		t.Fatalf("audited %d decisions, want the one schema verdict", len(audited))
	}
	if audited[0].Action != ActionLogOnly {
		t.Errorf("action = %s, want log_only", audited[0].Action)
	}
	// The violation spans two frames and must still be caught.
	if len(audited[0].Findings) == 0 {
		t.Errorf("the audited decision carried no findings")
	}
	// Audit-only: the client reads the frames the provider sent, byte for byte.
	if got := rec.Body.String(); got != frame1+frame2 {
		t.Errorf("the schema check rewrote the stream:\n got %q\nwant %q", got, frame1+frame2)
	}
}

// TestOutboundSchemaCleanStreamWritesNoRow is the control: a conforming stream
// costs no audit row and no rewrite.
func TestOutboundSchemaCleanStreamWritesNoRow(t *testing.T) {
	var audited []Decision
	rs := CompileResponseSchemaFromBody(schemaBody(citySchema))
	rs.Audit = func(d Decision, _ Target) { audited = append(audited, d) }

	rec := httptest.NewRecorder()
	out := NewOutboundFor(rec, NewEngine([]string{"pii"}, ActionLogOnly), nil, FormatOpenAI, nil)
	out.schema = rs
	if _, err := out.Write([]byte(chunk(`{"city":"Paris"}`))); err != nil {
		t.Fatalf("write: %v", err)
	}
	out.Close()
	if len(audited) != 0 {
		t.Errorf("conforming stream audited %d decisions", len(audited))
	}
}
