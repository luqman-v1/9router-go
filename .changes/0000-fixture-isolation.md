### Isolate offline provider fixtures

- Exclude seeded accounts from chat fallback and private-gateway tests. Route ElevenLabs voices and Qoder catalog checks to local fixtures.
- Check Gemini 400 responses without deleting existing dump files or symlinks. Skip the symlink case only when Windows reports a missing symlink privilege. Fail on other probe errors or a missing dump directory.
