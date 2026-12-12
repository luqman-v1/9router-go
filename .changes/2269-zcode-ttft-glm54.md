### fix(zcode): stream SSE without buffering the whole turn, list glm-5.4

- The ZCode envelope check read the entire upstream body before streaming, so an SSE reply was buffered until EOF: first-token latency collapsed into total latency (8.5s TTFT, `total − ttft` of 1–2 ms in every request record). Event-stream responses now skip the pre-read and flow frame by frame; the JSON error envelope (quota, bare ACK, identity gate) keeps the check because it is not SSE.
- `zcode/glm-5.4` added to the static model registry and the dashboard catalog. ZCode has no live model discovery, so a new plan-lane model never appears on its own. Caps already resolve to a 1M window / 131072 max output.
- Verified with `go vet`, the executor and providers test suites, and live `requestDetails` rows showing TTFT of 0.9–2.0s against totals of 3.1–9.0s.
