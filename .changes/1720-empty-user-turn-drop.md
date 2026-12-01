### Fixed
- Drop empty `user` and `system` turns during Claude-to-OpenAI translation, OpenAI request filtering, and `commandcode-goat` chat sanitization instead of forwarding `{"role":"user"}` or empty content strings that strict OpenAI-compatible upstreams reject with HTTP 400.
