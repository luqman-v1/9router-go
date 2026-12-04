### refactor(executor): split the Perplexity web request build from its SSE reader and writer

`internal/proxy/executor/perplexity_web.go` was 804 LOC. The request/response
split falls where the code already changes shape: building a prompt and an
envelope, versus reading the event stream and re-emitting it as OpenAI.

| File | LOC | Domain |
|---|---:|---|
| `perplexity_web.go` | 455 | Request construction: the model/thinking maps and consts, `pplxSessionEntry`, the session store (`pplxSessionKey`/`Lookup`/`Store`), `pplxMessage`, `pplxParsed`, `parsePplxMessages`, `pplxContentText`, `cleanPplxResponse`, `ForwardPerplexityWeb`, `buildPplxQuery`, `pplxToolsHint`, `buildPplxEnvelope`, `nullableString`, `randomUUID` |
| `perplexity_web_stream.go` | 372 | `pplxEvent`, `readPplxEvents` (192 lines), `streamPplxAsOpenAI`, `replayPplxAsOpenAI`, `writeOpenAIError` |

No behavior, model mapping, session key, envelope field, or SSE framing
changed. Declaration set 22→22; the non-blank line multiset is identical apart
from the one extra `package`/`import` header.

`readPplxEvents` keeps its 192 lines whole: it is a single dispatch over the
upstream's event types, and every branch writes into the same `emit` callback
that decides whether reading continues. Cutting it would mean reconstructing
that continuation state in a caller.

Refs #1516
