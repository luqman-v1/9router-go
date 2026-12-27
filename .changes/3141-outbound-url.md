### fix(proxy): validate outbound request URLs through one helper

- Added `handlerutil.NewOutboundRequest`, which checks the URL is an absolute http(s) URL with a host and no whitespace/control bytes and builds the request from the checked value. All 47 outbound provider dial sites (media, chat, dashboard probes, OAuth/OIDC, proxy gemini, tunnel healthcheck, guardrail hooks) use it. Clears all 47 `go/request-forgery` CodeQL alerts (#108-#154).
