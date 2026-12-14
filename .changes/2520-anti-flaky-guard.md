### feat(chat): anti-flaky guard — retry degenerate 200s on another account

- Some upstreams answer HTTP 200 with an empty body or a degenerate repetition loop ("OK.OK.OK..."). Finished non-streaming chat responses are now inspected: a flaky verdict retries the same model on another account instead of serving the broken answer.
- The guard never flags tool-call or reasoning-only turns, retries at most twice (9router-pro v0.5.104-pro.4 default), fails open by serving the last flaky response when the account pool runs out, and stamps `x-9router-antiflaky-retries` on the answered response.
- Live streams are untouched: they keep the existing peek window and are never buffered for inspection.
- Source: 9router-pro v0.5.104-pro.4 (operator behaviour, not upstream parity).