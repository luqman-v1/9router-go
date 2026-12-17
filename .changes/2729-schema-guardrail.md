### feat(guardrails): response JSON-schema validation

Portkey-guardrails parity (docs.portkey.ai/docs/product/guardrails): a response-direction JSON Schema check, fed by the standard policy actions. The request side already forwards (or downgrades) `response_format: json_schema`; nothing checked the answer against it — a model that ignored the schema passed through silently and broke the caller's parser downstream.

- A request carrying `response_format: json_schema` now has every answer validated in-gateway against the schema it asked for, on both the buffered and the streamed path (`github.com/santhosh-tekuri/jsonschema/v5`, already a dependency — no new dependency, no external service).
- Armed by the request alone: traffic without a schema pays one context lookup and nothing else. The default verdict is the flag action — the answer passes through and a `GuardrailLog` row records it. A policy naming the `json_schema` detector supplies its own action: `block` refuses the answer with the standard guardrail 451 error body on the buffered path.
- Findings carry the failure's location and keyword (`/city: required`), never the content that failed — the `GuardrailLog.Findings` rule holds.
- Only a JSON-parseable response is validated; an unparseable relay passes with a flag, never a refusal. Tool-call turns are skipped, and the fenced answer is judged after the `jsonfence` unwrap the client itself receives. A schema that does not compile (including one referencing a remote `$ref` — the compiler registers no loaders, so nothing dials out) fails open into "no validation".
- Streamed answers are judged once the stream ends; the verdict is audit-only there, since the bytes are already on the wire when the last frame lands.
