### Fixed

- Update the active DeepSeek web stream channel before returning on empty fragment content so subsequent `APPEND` chunks after empty `RESPONSE`, `ANSWER`, or `THINK` marker fragments route to the right channel.
