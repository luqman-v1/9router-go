### fix(media): dispatch the combo lane dedicated media providers

- The combo lane now reaches uc-web image/video, veoaifree-web image/video, grok-web image/video, and Codex transcription instead of falling through to the generic forwarder.
- Codex transcription keeps the model guard, so a combo member is not sent to the fixed Codex endpoint with an unsupported model id.
- Verified with a combo regression test that reaches the uc-web lane; the full media suite passes except the host's pre-existing DNS case.