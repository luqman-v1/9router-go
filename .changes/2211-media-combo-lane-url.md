### fix(media): build combo media URLs with the direct lane rules

- The combo generic forwarder appended the gateway route onto a registry `BaseURL` that already ends in `/v1`, producing `/v1/v1/audio/speech`.
- The combo and direct lanes now share one URL builder that also honours a provider's dedicated lane URL unless the connection overrode its base URL.
- Verified with a combo fake-upstream test for the normalized path and a table test for image/TTS/STT lane URLs.