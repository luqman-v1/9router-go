### fix(media): never retry a proxied connection's failed attempt direct

- A proxy-pool connection whose proxied request failed at the transport level was retried direct from the host's real IP with the connection's provider credentials; the direct retry legs in `doDirectOrClient` and the systemone lane are now skipped for any connection carrying an egress override, so a proxy hiccup lands in the normal rotation loop instead (#2921).
- The no-credential bing/google/edge synthesizer lanes keep their single direct retry.
