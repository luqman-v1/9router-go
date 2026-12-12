### fix(nvidia-tts): stop rotating accounts on non-retryable failures

- `tryNvidiaTTSConn` now reports whether a failure is retryable and whether it already wrote the response.
- The NVIDIA TTS loop now matches the sibling TTS lanes: it stops when the request is pinned, the failure is non-retryable, the caller cancelled, or the connection was already tried.
- Verified with a two-connection fake upstream that answers 400: exactly one upstream call, and the caller sees that upstream error.