### refactor(executor): split the Zed lane by model, request and response

`internal/proxy/executor/zed.go` was 1035 LOC and carried five concerns: the
model resolution with its catalogue cache, the request envelope and its
per-provider bodies, the Gemini lane, the reply translation, and the serving
lane itself.

| File | LOC | Domain |
|---|---:|---|
| `zed.go` | 328 | serving lane: forward, stream pipe, whole-body write, token refresh |
| `zed_model.go` | 147 | wire-model resolution, live catalogue and its bounded cache |
| `zed_request.go` | 204 | completion envelope, Anthropic/Responses provider bodies |
| `zed_google_request.go` | 128 | Gemini provider body and its stream aggregation |
| `zed_response.go` | 268 | Claude SSE aggregation, Responses → chat conversion |
| `zed_json.go` | 28 | tolerant readers over a decoded JSON value |

The moved code is byte-identical and stays in the same package, so the exported
surface (`ResolveZedModel`, `BuildZedCompletionBody`, `ZedWireModel`,
`ZedModelOverrides`) and every internal lane keep their behaviour. `zed.go`
drops to 328 LOC, under the 500-line review threshold.

Verification:

```
go build ./...
go test ./internal/proxy/executor/... -count=1 -timeout 900s   # 1869 pass
go test ./... -count=1 -timeout 1800s
go vet ./internal/proxy/executor/...
```

Refs #1516
