### test(tunnel): the unresolvable-hostname test no longer depends on the host's DNS

- `TestDiagnoseHostnameRejectsUnresolvable` stubs its lookups, so it passes behind resolvers that give every name an address (#3097). Outside tests, the tunnel health check resolves names as before.
