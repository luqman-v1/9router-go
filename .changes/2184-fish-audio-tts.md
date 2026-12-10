### media

- Fish Audio TTS now works through its own lane (upstream decolua/9router#ca0a1345): the model id rides the HTTP `model` header, an explicit voice arrives as `reference_id` (the model's `/voice` segment first, then the body voice), and synthesis POSTs the configured base URL itself instead of the generic funnel's `/v1/audio/speech` appended to it. The four ttsConfig models (`s2.1-pro-free`, `s2.1-pro`, `s2-pro`, `s1`) are registered with kind `tts` so they stay off the LLM list.
