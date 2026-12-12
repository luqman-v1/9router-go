---
type: fix
surface: proxy
---

Hold the Codex/Responses SSE handshake before committing the client stream, so a startup overload (`server_is_overloaded`, `service_unavailable_error`, `model_at_capacity`, "at capacity") arriving inside the HTTP 200 stream now fails over to the next account as a clean 503 instead of a committed stream that dies on its first error frame. Mirrors upstream decolua/9router `6677f5ab` (`CODEX_SSE_BOOTSTRAP_MAX_EVENTS`): handshake events (`response.created`, `response.in_progress`, `codex.rate_limits`, `codex.response.metadata`) are held up to 16 frames / 64 KiB, released at the first output-carrying event; non-overload in-band errors are still forwarded in-stream. Unlike upstream there is no account-count signal in the request context, so the hold applies regardless of eligible-account count — with a single account the 503 simply exhausts fallback instead of being relayed in-band.
