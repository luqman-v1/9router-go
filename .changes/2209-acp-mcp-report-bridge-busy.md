### fix(acp): report a busy MCP tool bridge instead of silently dropping calls

- A `tools/call` that could not be enqueued used to be discarded while the agent was told it had been accepted.
- The bridge now answers a JSON-RPC `-32603` error so the caller retries instead of waiting for a result that never arrives.
- Verified with a full-queue bridge regresion and the existing ACP suite.