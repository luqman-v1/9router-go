### fix(chat): resolve the antigravity upstream error through errors.As
- why: the failure contract (404 model park, 409/429 quota handling) dies silently the day the forward path wraps the error once — §4.E asks for errors.As and the fallback lane already uses it
- what: extract the error block into `handleAntigravityUpstreamError` inspecting via `errors.As`; call site unchanged otherwise
- how verified: wrapped-404 and wrapped-429 tests red under the bare assertion, green after; full chat package green
