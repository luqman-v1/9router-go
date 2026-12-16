### fix(tts): route OpenRouter speech through the /audio/speech endpoint

Upstream parity: decolua/9router@689b2138.

- OpenRouter rejects speech models sent to Chat Completions and points callers at `/api/v1/audio/speech`; the openrouter entry now declares that TTS URL, so a speech request resolves to the speech lane with the upstream content type instead of riding the chat lane.
- `elevenlabs/eleven-v4-turbo` and `fish-audio/drama-3` are published in the openrouter catalog and classified `tts`, so they stay out of the chat list.
- The binary/JSON response split is unchanged — `writeTTSResponse` already maps `response_format: json` to the base64 body upstream keeps.
- Verified red on base (TTSURL empty, both ids absent, kinds unset) and green on branch with the providers suite plus `TestMultimodalPathOpenRouterSpeech` pinning the routing decision.
