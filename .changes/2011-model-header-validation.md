### fix(chat): reject model names that cannot be a header value

The client's `model` travels into outbound HTTP header values on several lanes —
the gemini-cli `User-Agent`, freebuff's `x-freebuff-model`, autoclaw's
`X-Request-Model` — so a control character in it failed at the transport with an
opaque error instead of at validation. All three chat entry points
(`/v1/chat/completions`, `/v1/messages`, `/v1/responses`) now answer such a
request with the same `400 malformed request: model name contains invalid
characters` the other malformed-body rejections use, before any upstream
dispatch.

- The check is `httpguts.ValidHeaderFieldValue`, the rule the upstream codec
  applies: SP and HTAB stay valid, only controls and DEL are refused, so
  `provider/model(high)`, `:free` and `@cf/...` ids keep routing.
- Prior art: agent-router `102b6e11c2`.

Verification:

```
go test ./internal/handlers/chat/ -run 'TestHandleRequest_InvalidModelHeaderValue|TestHandleRequest_ValidModelStillRoutes'
   # 400 for control-character models, valid ids still route
```

Refs #2006, PR #2011