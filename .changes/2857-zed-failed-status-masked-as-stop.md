### fix(zed): surface a failed status as the in-band error frame, not a stop chunk

- Emit `proxy.BuildStreamErrorBytes(http.StatusBadGateway, "[Zed error] …", proxy.SSEFormatOpenAI)` for a `failed` status in `zedUnwrapLine` (object and bare-string forms) instead of a fabricated `chat.completion.chunk` with `finish_reason: "stop"`, so the refusal is detected by `DetectInbandSSEError`, reported as an upstream failure, and combo failover rotates instead of billing the turn as served.
- Write a payload that already carries `data: ` framing verbatim in `zedJSONLToSSE` so the bridges see the exact in-band error shape.
- Add `TestZedFailedStatusEmitsInbandError` proving the framed stream carries a detectable 5xx in-band error frame and no stop-terminated content chunk; the pre-existing status-frame test keeps passing.
