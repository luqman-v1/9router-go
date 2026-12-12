### Dashboard — TTS picker

- The TTS example card's model selector now merges the provider's custom models registered for kind 'tts' — the kind filter runs before dedupe, so a same-ID chat registration can no longer hide the typed model — and the list reloads when the provider's custom models change.