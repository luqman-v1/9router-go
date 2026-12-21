### fix(media): gate mimo TTS behind model access

- The xiaomi-mimo branch of `/v1/audio/speech` left `forwardTTSRequest` behind and carried no `EnforceModelAccess` call, so a key whose allowed-models excluded the mimo model was served anyway; the branch now runs the same gate `tts_forward.go` applies to its locally-synthesising lanes before any upstream attempt (#2912).
- The mimo dispatch probe resolves against the request context instead of `context.TODO()`, so it cancels with the request.
