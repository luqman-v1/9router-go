### fix(media): cap the ElevenLabs STT upstream read at 32MiB

- `tryElevenLabsSTTConn` bounded its upstream read at 32MiB with an explicit `elevenlabs stt response exceeded size limit` failure, mirroring `readCodexSTTResponse` — it was the last media lane reading the upstream body unbounded (xai 4MiB, gemini 16MiB, elevenlabs_tts/fish 10MiB) (#2954).
- A verbose_json reply for a long recording reaches tens of MB and a misconfigured `BaseURL` endpoint could stream indefinitely into per-request memory; normal replies pass through byte-identical.
