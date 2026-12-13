### Fixed

- RTK: a tool output that no filter changes no longer reports a compression. `CompressMessagesWithConfig` set `compressed = true` after every call to `CompressTextWithCommand`, even when the text came back unchanged, so the request body was re-serialised (canonical JSON, different bytes) and the handler logged a zero-token compression. The flag now follows an actual content change.
