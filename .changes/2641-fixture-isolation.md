### Isolate offline provider fixtures

- Exclude seeded accounts from chat fallback and private-gateway tests. Route ElevenLabs voices and Qoder catalog checks to local fixtures.
- Check Gemini 400 responses without deleting existing dump files or symlinks. Skip the symlink case only when Windows reports a missing symlink privilege. Fail on other probe errors. When Windows has no `/tmp`, verify the 400 leaves it absent instead of creating a shared directory for the test.
