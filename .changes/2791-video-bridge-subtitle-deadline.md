### fix(media): give the subtitle probe its full 10-second deadline

- `videoBridgeSubtitleDeadlineMs` was passed directly as a `time.Duration`, so the subtitle probe deadline was 10 microseconds instead of 10 seconds and could return 504 under load.
- Use a typed `videoBridgeSubtitleDeadline = 10 * time.Second` in the handler and the ffmpeg subtitle loop.
- Verified with `go test -race -count=1 ./internal/handlers/media -run '^TestVideoBridge'`.
