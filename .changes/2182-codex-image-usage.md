### media

- Codex image answers now return the usage the upstream reported (upstream decolua/9router#c430752d): the JSON body carries an `usage` member mirroring the upstream object (member names and `*_tokens_details` included), and the response carries `X-Usage-Prompt-Tokens` / `X-Usage-Completion-Tokens` / `X-Usage-Total-Tokens` with `Access-Control-Expose-Headers`. Both call sites — the Responses stream path and the native Images edits path — are covered. A turn the upstream never billed keeps the previous response shape byte-for-byte: no `usage` member and no usage headers.
