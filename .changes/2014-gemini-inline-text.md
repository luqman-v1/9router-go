### fix(translator): preserve Gemini inline text as bounded UTF-8
The Gemini-compatible `generateContent` endpoint
(`/v1beta/models/{model}:generateContent`) converted every `inlineData`
part into an OpenAI `image_url` block, so text and JSON attachments were
mislabeled as images instead of being passed to the model as text.
`convertGeminiClientContent` in `internal/translator/gemini_client.go` now
decodes bounded UTF-8 `text/*` and `application/json` / `+json` payloads
from base64 into text blocks, in part order. Image parts keep their
MIME/data unchanged as `image_url`. Unsupported binary, invalid
base64/UTF-8, and decoded text over 1 MiB are rejected so the handler
returns HTTP 400 instead of mislabeling or dropping the bytes.
Deliberate divergence from decolua/9router `master@90e7293152`
(`fix(antigravity): preserve inline text attachments`): that commit also
transcodes declared charsets and treats XML/YAML as text; this port is
narrower per the issue scope — UTF-8 text and JSON only, no charset
transcoding, XML/YAML keep their existing `image_url` path.
Verification:
```
go test ./internal/translator/ -run 'TestGeminiClientInline|TestGeminiClientInlineDataBecomesAnImageBlock' -count=1
go test ./internal/translator/ -count=1
gofmt -l internal/translator/gemini_client.go internal/translator/gemini_client_test.go
go vet ./internal/translator/
```
The new test fails on `main` (every inlineData became image_url) and
passes on this branch.
Closes #2005