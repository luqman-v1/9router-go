### Fixed

- Split `retryable` and `written` flags in `tryElevenLabsTTSConn` so ElevenLabs TTS fails over on transport errors and retryable upstream statuses (such as 429), stops immediately without rotating on 400/404/422 client errors, and returns a JSON error instead of an empty 200 when all connections fail.
