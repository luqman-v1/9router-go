### fix(responses): enforce session caps and the total request deadline on /v1/responses

- Run `enforceSessionCaps` beside the tag-budget block in `HandleResponses`, so the #2721 per-session budget and iteration ceilings (a key's `MaxBudgetPerSession` / `MaxIterations` / `RequireSessionID`) finally cover the lane Codex CLI agent loops ride; the second call of a capped session now answers `429 insufficient_quota` instead of dispatching forever.
- Install `WithTotalRequestDeadline(ctx, h.totalRequestTimeout(ctx))` before the lease block, matching the Chat Completions and Messages lanes, so a request parked in a combo fallback or on a hung upstream answers `504` within the operator's `TotalRequestTimeoutMs` bound instead of hanging.
- Add `responses_lane_guards_test.go`: a `MaxIterations=1` key refuses the second `/v1/responses` call with 429, and a 300ms bound cuts a stalled upstream with the deadline message (both RED on the pre-fix tree, GREEN here).
