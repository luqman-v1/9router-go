### fix(antigravity): carry native trajectory labels inside the generateContent request

- The native trajectory labels (`trajectory_id`, `last_step_index`, `used_claude`, `used_claude_conservative`) now ride inside the inner Gemini request beside `sessionId`, and the Cloud Code envelope no longer sends a top-level `labels` field. Google rejects that top-level field with `400 INVALID_ARGUMENT: Unknown name "labels": Cannot find field`, which broke Antigravity chat on 1.9.20-exp.7; the inner `GenerateContentRequest.labels` field is the schema upstream `2ed59a16` addresses.
- Caller labels are kept inside the request, with the identity labels winning on collision.
- Restores the inner-request placement from #2532 that #2705 reversed; image-generation requests already carried labels only inside the request and are unchanged.
- Verified live against Antigravity: the pre-fix build returned `400 Unknown name "labels"`, while the fixed build returned `200 OK` for both `gemini-4-hydrogen-medium` and `gemini-helium-medium`.
