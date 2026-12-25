### test(media): the web-fetch private-target test no longer depends on the host's DNS

- `TestTargetPrivate_RespectsAllowPrivateNetworking` answers its hostnames from a fixed table, so it passes behind resolvers that map every name into `198.18.0.0/15` (#3098). The guard still uses the system resolver outside tests.
