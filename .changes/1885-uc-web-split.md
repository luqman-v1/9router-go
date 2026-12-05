### refactor(media): split the UC web session from its image and video handlers

`internal/handlers/media/uc_web.go` was 886 LOC. It held three things a reader
approaches separately: the model catalog and cookie/JWT plumbing, the session
lifecycle (mint, rotate, poll, download), and the two request handlers.

| File | LOC | Domain |
|---|---:|---|
| `uc_web.go` | 288 | Catalog + identity: the error codes, `ucImageModel`/`ucVideoModel`, `ucAspectDims`, `ucImageCatalog`, `ucVideoCatalog`, `ucMediaError` + `ucFail`, `ucCookieJar` + parse/header, `ucDecodeJWT`, the data-URL regex, `ucSession`, `ucAspectFor`, `ucImageModel.upstream` |
| `uc_web_session.go` | 340 | Session lifecycle: `ucMintSession`, `ucReadSetCookie`, `ucWithRotatedClient`, `ucPollResult`, `ucDownload`, `ucResolveImageBytes`, `withUcSession`, `updateUcCookieHeader`, `ucPostJSON`, `ucPostJSONInto` |
| `uc_web_handlers.go` | 301 | `handleUcWebImage`, `handleUcWebVideo`, `ucVideoAspect`, `writeUcMediaJSON`, `toPositiveInt`, `writeUcMediaError`, `ValidateUcWebCookie` |

No behavior, endpoint, catalog entry, or cookie-header rule changed.
Declaration set 33→33; the non-blank line multiset is identical apart from the
two extra `package`/`import` headers.

`ucMintSession` (117 lines) stays whole: it is one cookie-minting exchange with
its own retry inside, and cutting it would separate the rotation write from the
request it rotates for.

Refs #1516
