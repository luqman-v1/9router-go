package guardrails

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v5"

	"9router/proxy/internal/jsonfence"
)

// schemaCtxKey carries the request's compiled response schema.
type schemaCtxKey struct{}

// maxSchemaFindings caps the violations one decision lists. A pathological
// document can fail hundreds of rules; the audit row needs the shape of the
// failure, not every leaf of it.
const maxSchemaFindings = 10

// ResponseSchema is the request's response_format.json_schema, compiled and
// ready to judge answers against.
//
// It rides the request context rather than the resolved policy: the schema is
// a property of what the CALLER asked for, so the check is armed by the
// request alone — a traffic shape that carries no schema pays nothing. The
// action still follows the policy vocabulary: a policy naming the json_schema
// detector supplies its action, everything else flags.
type ResponseSchema struct {
	compiled *jsonschema.Schema
	// Audit records the decisions taken for requests no policy covers. A
	// resolved policy supplies its own sink and this one is ignored.
	Audit Audit
}

// CompileResponseSchemaFromBody extracts response_format.json_schema.schema
// from a request body and compiles it. It returns nil when the request carries
// no schema, and when one is present but does not compile: a schema the
// gateway cannot read must not break the request, and the compiler registers
// no loaders, so a schema referencing a remote $ref fails here rather than
// dialing out mid-request.
func CompileResponseSchemaFromBody(body []byte) *ResponseSchema {
	var probe struct {
		ResponseFormat struct {
			Type       string `json:"type"`
			JSONSchema struct {
				Schema jsontext.Value `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil
	}
	if probe.ResponseFormat.Type != "json_schema" || len(probe.ResponseFormat.JSONSchema.Schema) == 0 {
		return nil
	}
	compiled, err := jsonschema.CompileString("response_format.json_schema.schema", string(probe.ResponseFormat.JSONSchema.Schema))
	if err != nil {
		return nil
	}
	return &ResponseSchema{compiled: compiled}
}

// WithResponseSchema records the compiled schema on the request context, so
// the outbound taps — buffered and streamed, handler and executor — judge
// every answer the request produces against it.
func WithResponseSchema(ctx context.Context, rs *ResponseSchema) context.Context {
	if ctx == nil || rs == nil {
		return ctx
	}
	return context.WithValue(ctx, schemaCtxKey{}, rs)
}

// ResponseSchemaFrom returns the request's compiled response schema, or nil
// when the request carries none.
func ResponseSchemaFrom(ctx context.Context) *ResponseSchema {
	if ctx == nil {
		return nil
	}
	rs, _ := ctx.Value(schemaCtxKey{}).(*ResponseSchema)
	return rs
}

// schemaActionFor resolves the action a schema verdict takes. Only a policy
// that names the json_schema detector supplies its own action — and only
// block is enforceable, since a schema verdict has nothing to mask. Every
// other configuration flags: the check is armed by the request, so its
// default must be the one that cannot break traffic.
func schemaActionFor(e *Engine) Action {
	if e != nil && e.runs("json_schema") && e.action == ActionBlock {
		return ActionBlock
	}
	return ActionLogOnly
}

// schemaDecision builds the decision for a set of schema violations. The
// findings carry the locator of each failure — where it happened and which
// rule — never the content that failed, because the audit log must not hold
// the answer it judged.
func schemaDecision(violations []string, action Action, summary string) *Decision {
	shown := violations
	if len(shown) > maxSchemaFindings {
		shown = shown[:maxSchemaFindings]
	}
	findings := make([]Finding, 0, len(shown))
	for _, v := range shown {
		findings = append(findings, Finding{Detector: "json_schema", Entity: v, Severity: SeverityMedium})
	}
	reason := summary
	if len(violations) > len(shown) {
		reason += fmt.Sprintf(" (%d more not listed)", len(violations)-len(shown))
	}
	return &Decision{Detector: "json_schema", Action: action, Findings: findings, Reason: reason}
}

// reportSchemaDecision sends a schema verdict to the sink that applies: the
// resolved policy when one exists, the request's own sink otherwise.
func reportSchemaDecision(p *Policy, rs *ResponseSchema, d *Decision) {
	if p != nil {
		p.AuditDecision(d)
		return
	}
	if rs.Audit != nil {
		rs.Audit(*d, Target{})
	}
}

// checkBody judges a whole buffered response against the request's schema. It
// returns the decision to audit, or nil when the body conforms (or carries no
// answer the schema applies to).
//
// Only a JSON-parseable response is validated. A body the gateway cannot
// parse passes with a flag, never a refusal: an unparseable relay is not the
// failure this check polices, and turning one into an error would punish the
// caller for an upstream's broken envelope.
func (rs *ResponseSchema) checkBody(ctx context.Context, p *Policy, body []byte) *Decision {
	action := ActionLogOnly
	if p != nil {
		action = schemaActionFor(p.Engine)
	}
	// The fenced answer is unwrapped on the same path right after this check
	// (jsonfence.ApplyContents), so the schema judges the document the caller
	// will actually parse, not the fence a model wrapped it in.
	b := jsonfence.ApplyContents(ctx, body)
	var payload any
	if err := json.Unmarshal(b, &payload); err != nil {
		return schemaDecision(
			[]string{"(response): not JSON-parseable"},
			ActionLogOnly,
			"response is not JSON-parseable; response_format json_schema not checked",
		)
	}
	violations := rs.completionViolations(payload)
	if len(violations) == 0 {
		return nil
	}
	return schemaDecision(violations, action, "response does not match response_format json_schema")
}

// completionViolations validates every message content of a chat completion
// against the schema, returning one locator per violation. A turn that
// answered with a tool call carries no structured document, so its choice is
// skipped rather than failed.
func (rs *ResponseSchema) completionViolations(payload any) []string {
	top, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	choices, ok := top["choices"].([]any)
	if !ok {
		return nil
	}
	var out []string
	for i, c := range choices {
		choice, ok := c.(map[string]any)
		if !ok {
			continue
		}
		msg, _ := choice["message"].(map[string]any)
		if msg == nil {
			continue
		}
		if tcs, _ := msg["tool_calls"].([]any); len(tcs) > 0 {
			continue
		}
		content, ok := msg["content"].(string)
		if !ok || strings.TrimSpace(content) == "" {
			continue
		}
		for _, v := range rs.contentViolations(content) {
			out = append(out, fmt.Sprintf("(choices/%d/content) %s", i, v))
		}
	}
	return out
}

// contentViolations validates one answer document against the schema,
// returning locators of the form "instanceLocation: keyword".
func (rs *ResponseSchema) contentViolations(content string) []string {
	var doc any
	if err := json.Unmarshal([]byte(content), &doc); err != nil {
		return []string{"(content): not valid JSON"}
	}
	err := rs.compiled.Validate(doc)
	if err == nil {
		return nil
	}
	var ve *jsonschema.ValidationError
	if !errors.As(err, &ve) || ve == nil {
		return []string{"(content): schema validation failed"}
	}
	return leafLocators(ve)
}

// leafLocators flattens a validation-error tree into "instanceLocation:
// keyword" locators. The keyword path names which rule failed and the
// instance location names where; the message itself is deliberately left out,
// because keyword messages may embed the offending value and the log must
// never carry the content it judged.
func leafLocators(ve *jsonschema.ValidationError) []string {
	if len(ve.Causes) == 0 {
		kw := strings.TrimPrefix(ve.KeywordLocation, "#")
		loc := ve.InstanceLocation
		if loc == "" {
			loc = "(root)"
		}
		return []string{loc + ": " + kw}
	}
	var out []string
	for _, c := range ve.Causes {
		out = append(out, leafLocators(c)...)
	}
	return out
}

// checkStream judges a streamed answer once the stream has ended. The text is
// the joined model text the outbound window already decoded — the same string
// the buffered path would have validated as one message content.
//
// The verdict is audit-only by construction: a stream's bytes are on the wire
// before the last frame lands, so no action here can take the answer back.
// The row is the operator's signal; a policy that demands block records that
// verdict honestly even though the wire could not be cut.
func (rs *ResponseSchema) checkStream(content string, engine *Engine) *Decision {
	if strings.TrimSpace(content) == "" {
		// A turn that produced no text — tool calls, a keep-alive only
		// stream — carries nothing the schema applies to.
		return nil
	}
	violations := rs.contentViolations(content)
	if len(violations) == 0 {
		return nil
	}
	return schemaDecision(violations, schemaActionFor(engine), "streamed content does not match response_format json_schema")
}
