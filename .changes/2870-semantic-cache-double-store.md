### perf(chat): store semantic-cache responses once per request

- Delete the two direct `h.SemanticCache.Store` blocks in `handleJSONResponse` (`forward_response.go`, the `!translate` body branch and the `translate` translated branch): the capture defer armed in `HandleChatCompletions` already stores the identical bytes, so every cacheable non-stream miss ran `Cache.Store` twice — a duplicate memory Put plus a duplicate persistent-store write per request.
- The hit path returns before the defer arms, so served-from-cache responses were never affected; bypass/force-refresh still store the fresh answer through the same defer.
- Add `TestChatHandler_SemanticCacheStoresOnce` with a counting `semanticcache.Store` spy driven through `HandleChatCompletions` on the custom openai-compatible node lane: 2 stores before the fix, exactly 1 after; the existing force-refresh/second-request-hit e2e keeps passing.
