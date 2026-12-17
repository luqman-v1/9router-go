### fix(antigravity): drop inner-request labels; keep wrapper labels only

Chat lane: `WrapForAntigravity` stopped injecting native trajectory `labels` into
the inner Gemini `generateContent` body (labels the wrapper already carries
beside `requestId`). Google rejects the unknown root field "labels" on
generateContent, surfacing as INVALID_ARGUMENT on the Gemini/Antigravity lane.
The wrapper keeps `labels`, `RequestID`, `SessionID` unchanged; the inner
request carries none. Image lane untouched (it puts labels only on the inner
image payload, no wrapper labels).
