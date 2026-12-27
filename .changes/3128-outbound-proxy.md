### Settings

- The global outbound proxy (`outboundProxyEnabled`/`outboundProxyUrl`/`outboundNoProxy`) now governs the gateway's own outbound egress — OAuth token exchanges, per-connection usage fetchers and connection probes — with pro's scheme allowlist (http/https/socks5/socks4/socks5h/socks4a; socks4/socks4a have no Go dialer and fall back to direct with a warning) and NoProxy host/suffix matching, and a settings restore that carries a proxy URL re-applies it without a restart (9router-pro operator control per `outboundProxy.js`/`initOutboundProxy.js`, not an upstream-parity claim).
