### fix(media): codex image scanner holds hi-res frames and surfaces stream errors

- `parseCodexImageStream` now buffers up to 32MiB per line (matching the sibling image lanes) and reads `scanner.Err()` after the loop: a hi-res base64 result riding one multi-MB `data:` line is no longer silently dropped and billed as "the account may not be entitled", and a dead stream returns an explicit `codex image frame exceeded 32MiB` / `codex image stream read failed` instead (#2911).
- The error attaches only when no image was recovered, so a billed image is never discarded because trailing data failed and an upstream error frame keeps its own message.
