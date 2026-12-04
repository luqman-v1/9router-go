### refactor(media): split the model test probe by lifecycle, verdict and body parsing

`internal/handlers/media/model_test_ping.go` was 811 LOC. The file ran one
probe end to end, and its three stages have no shared state:

| File | LOC | Domain |
|---|---:|---|
| `model_test_ping.go` | 349 | Driving the probe: `testModelTimeout`, the kind consts, `testModelRequest`, `HandleTestModel`, `ProbeModelForHealth`, `probeModel`, `dispatchProbe`, `isProbeKind`, `probePath`, `probePayload`, `probeFor`, `jsonProbe`, `silentWAV`, `testModelResult`, `readProbeResult`, `hasReceivedFirstToken` |
| `model_test_verdict.go` | 144 | Deciding what the answer means: `cooldownMarkers`, `cooldownVerdict`, `extractEarliestReset`, `verdictForKind`, `chatVerdict` |
| `model_test_body.go` | 363 | Reading the response body: `probeBody` + its eleven predicate/accessor methods, `probeChoice`, `jsonTextString`, `probeText`, `probeErrorText`, `providerStatus`, and the HTML fallback (`sanitizeHTMLBody`, `looksLikeHTML`, `extractTitle`, `htmlTag`, `stripTags`, `probeDetail`, `truncateDetail`) |

No behavior, status classification, cooldown marker, or truncation limit
changed. Declaration set 47→47; the non-blank line multiset is identical apart
from the two extra `package`/`import` headers.

`probeBody` keeps all eleven of its methods with the type: each one answers a
question about the same decoded document, and the verdict functions in
`model_test_verdict.go` consume them as a set. Splitting them by "has*" versus
"error*" would scatter one decoder across two files.

Refs #1516
