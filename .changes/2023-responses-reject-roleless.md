### fix(responses): reject roleless messages on bridged requests

A `/v1/responses` request bridged to Chat Completions forwarded an empty
`role` upstream and let the provider reject the call. An input item carrying a
missing, null or empty role — a typed `message`, or a typeless item that has
content — is now refused locally with a 400 naming the offending
`input[i].role`, before any provider contact.

- Droid's typeless items that do carry a role, tool calls, tool results,
  reasoning items and bare-string input are unchanged; a Responses-native
  upstream still receives the input exactly as sent, because the refusal runs
  inside the bridge only.
- Both call sites that convert a Responses body — `HandleResponses` and the
  opencode-zen chat lane — answer a client error (400, `Local`), never a 502
  and never an account cooldown.
- Ported from LiteLLM `0b1cab258843958ba93fe62a28bde2894b8fec8f`
  (`litellm/responses/litellm_completion_transformation/missing_role.py`),
  which rejects the same item shapes; the local `/v1/responses/input_tokens`
  parity that commit also carries does not exist here.

Verification:

```
go test ./internal/translator/... -count=1                                  # ok  15.8s
go test ./internal/handlers/chat/ -count=1                                  # ok 195.4s
go test ./internal/proxy/executor/ -count=1                                 # ok  25.2s
golangci-lint run --new-from-rev=$(git merge-base origin/main HEAD) ./...    # 0 issues
```

The new tests fail without the fix. With the translator hook and both
call-site guards reverted in place:
`TestResponsesToChatRequestRejectsRolelessMessages` and
`TestResponsesToChatRequestRolelessCheckStopsBeforeConversion` fail with
`ResponsesToChatRequest() error = nil, want a refusal`;
`TestHandleResponses_RolelessMessageIsRejectedLocally` fails with
`expected HTTP 400, got 200` (the fake upstream is contacted);
`TestZenChatLaneBodyMissingRoleStatus` fails with `err = nil, want a refusal`.

Refs #2010