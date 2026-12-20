### perf(executor): markTTFT takes the ttft pointer, not a throwaway Request

- The OpenAI-Responses and Responses-bridge streaming paths built a fresh
  `Request` struct per streamed SSE chunk just to hand TTFT and StartTime to
  `markTTFT` — one heap allocation on every token-sized frame of the busiest
  relay path.
- `markTTFT` now takes `(*int64, time.Time)`; the nil/zero guard moved inside
  it unchanged in effect, and every streaming executor passes `req.TTFT`
  directly.
- Signature pinned by the updated `ttft_stream_test.go` plus
  `TestMarkTTFT_PointerGuards` (nil pointer is a no-op, an already-stamped
  ttft is never overwritten).
