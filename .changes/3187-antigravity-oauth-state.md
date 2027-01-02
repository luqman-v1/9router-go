### fix(oauth): Antigravity dashboard connect sends its pending state

- The OAuth modal cleared the pending login from localStorage before auto-submitting the callback, so the Antigravity/agy-acp exchange went out with no `state` and was rejected as unknown or expired (#3186). The entry is now cleared by the exchange branch after the request is sent, covered by a Chromium e2e case asserting the submitted state.
