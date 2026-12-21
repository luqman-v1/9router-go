Gemini Live STT websocket writes now carry the same setup/turn deadline the reads use, so a stalled upstream surfaces as a 504 instead of wedging the request goroutine forever.
