### refactor(executor): split the Qoder COSY crypto from the forward loop and the attempt helpers

`internal/proxy/executor/qoder.go` was 851 LOC. The package already keeps Qoder
lanes apart by topic (`qoder_encoding.go`, `qoder_endpoints.go`,
`qoder_credentials.go`, `qoder_sse.go`, `qoder_queue.go`, …), so this continues
that layout:

| File | LOC | Domain |
|---|---:|---|
| `qoder.go` | 244 | COSY signing: `qoderRSAPublicKeyPEM`, `parseQoderPublicKey`, `pkcs7Pad`, `aesEncryptCBCBase64`, `rsaEncryptBase64`, `md5Hex`, `qoderCosySigPath`, `QoderCosyCreds`, `BuildQoderCosyHeaders`, `buildQoderCosyHeaders`, `qoderCosyCreds` |
| `qoder_forward.go` | 434 | The request loop: `qoderSilentTimeoutDefault`, `qoderSilentTimeout`, `ForwardQoder`, `qoderRewoundStreamError`, `qoderFirstFrameError`, `qoderErrorBody`, `qoderQueuedTimeout`, `qoderQueueAttemptReserve`, `qoderQueueFitsBudget` |
| `qoder_attempt.go` | 234 | Per-attempt plumbing: `qoderPayloadString`, `qoderSleep`, `qoderEndpoint`, `qoderRegionForEndpoint`, `qoderChatURL`, `qoderInferenceHost`, `qoderRejectMissingIdentity`, `qoderResolveCredential`, `qoderHTTPDoer`, `qoderBuildRequest`, `qoderRequestModelKey`, `qoderApplyChatHeaders`, `qoderModelSource`, `maxQoderSSEBytes`, `qoderNonStream` |

No behavior, signature, endpoint, or signing-input change. Declaration set
36→36; the non-blank line multiset differs only by the one checked-close fix
below plus the two extra `package`/`import` headers.

**The signing block is a security boundary.** `buildQoderCosyHeaders` and the
four crypto primitives it calls (`pkcs7Pad`, `aesEncryptCBCBase64`,
`rsaEncryptBase64`, `md5Hex`) move together with the key constant. A signing
change and a transport change are different reviews, and separating a primitive
from the function that decides what to sign is how a signature ends up computed
over the wrong bytes.

### Lint on the moved code

One `errcheck`: `defer resp.Body.Close()` → `defer func() { _ = resp.Body.Close() }()`.

Refs #1516
