### fix(translator): check JSON object prefix before SSE data: substring in RestoreToolNamesInPayload

- Check whether the trimmed payload starts with `{` before checking `bytes.Contains(chunk, []byte("data:"))` in `RestoreToolNamesInPayload`, so non-streaming JSON responses containing `data:` URIs or `data:` text are restored via `RestoreToolNames` instead of falling through `RestoreToolNamesInSSE` unchanged.
- Add `fingerprint_payload_test.go` covering OpenAI JSON with `data:` URIs, pretty-printed Claude JSON with `data:` text, SSE frames, and non-JSON passthroughs.
