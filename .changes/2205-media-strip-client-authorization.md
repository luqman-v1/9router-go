### fix(media): stop forwarding gateway credentials to media providers

- The direct and combo media paths cloned client headers and left `Authorization`, `Cookie`, and `Proxy-Authorization` on the upstream request.
- Provider authentication now supplies the only outbound credential, matching the chat lane's header construction.
- Verified with a fake-upstream test for a provider whose auth header is not `Authorization`.