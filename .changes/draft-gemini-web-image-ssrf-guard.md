### fix(executor): refuse private image URLs on the gemini-web lane

`geminiWebResolveImage` dialled the image URL a client named with no
private-address pre-flight, on `proxy.NewSafeTransport` whose dial guard is
skipped under the default `ALLOW_PRIVATE_NETWORKING` (unset = allowed), and
with no `CheckRedirect` policy. A `/v1/chat/completions` turn addressed to
`gemini-web` with an `image_url` part therefore read whatever
`http://127.0.0.1:PORT/...`, an RFC1918 peer, `169.254.169.254` — or a public
host's 302 into any of them — answered, and uploaded the bytes into the turn.

The lane now uses the control the media lanes already had:

- `handlerutil.AssertPublicURL` runs before the dial, so a refused target costs
  no connection and the caller gets a refusal that names the SSRF guard
  (403 `gemini-web: the image could not be fetched: private address blocked by
  SSRF protection`) instead of a transport error.
- The caller-supplied fetch is dialled through `proxy.NewStrictSafeTransport`
  (the vision bridge's `visionImageDownloadClient` control), whose connect-time
  guard refuses loopback / RFC1918 / link-local / metadata regardless of
  `ALLOW_PRIVATE_NETWORKING`, and covers the rebind between the pre-flight and
  the dial.
- Every redirect hop is re-judged by `geminiWebImageRedirectGuard` — the same
  policy and reason as `checkRedirectPublic` — so a public entry point cannot
  walk the gateway into an internal address.
- An image served by the origin the connection itself was configured with (a
  provider node's base URL) is the operator's own host, not client input: it
  keeps the transport that node has always been dialled with, and only its
  redirect hops are judged.

Verification (each case red before the fix, green after):

```
go test -count=1 -run 'TestGeminiWebResolveImage|TestGeminiWebImage|TestGeminiWebConfiguredImageOrigin|TestGeminiWebRefusesACallerSupplied|TestGeminiWebUploadsAnImageFromTheConfiguredOrigin|TestGeminiWebImageClientGuards' ./internal/proxy/executor/
go test -count=1 ./internal/proxy/executor/          # 33s, existing gemini-web suite green
gofmt -s -l internal/proxy/executor/                 # empty
```

Refs #2036