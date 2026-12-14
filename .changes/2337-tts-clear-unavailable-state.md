### fix(tts): clear unavailable account state after a successful speech request

- ElevenLabs and Xiaomi MiMo speech lanes now clear the account-level `unavailable` marker (`lastError`, `status=error`, cooldown) after serving audio, matching the fish-audio / Gemini / NVIDIA lanes.
- A connection a failed attempt parked as unavailable no longer needs an operator to clear it by hand once it serves a request again.
- Failure paths and probe traffic are unchanged: the marker is only cleared by a real served response.
