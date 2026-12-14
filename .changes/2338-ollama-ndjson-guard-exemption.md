### fix(stream): exempt Ollama NDJSON streaming from the non-SSE guard

- An ollama-family upstream whose stream arrives as `application/x-ndjson` is no longer read as a single JSON document by the non-SSE guard, which failed the parse and returned `502 upstream returned an unparseable body with status 200` for a healthy stream.
- The exemption is scoped to `ollama` / `ollama-local` **and** that media type: any other provider answering NDJSON, and an ollama provider answering HTML, still fails over with a 502.
- The body is relayed byte-for-byte under its own media type; reframing Ollama chunks as SSE would look like a successful empty answer to an OpenAI-shaped client.
