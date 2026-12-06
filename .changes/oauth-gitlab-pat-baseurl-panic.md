### Fixed

- Validate `baseUrl` as an absolute `http(s)` URL with a host and check `http.NewRequestWithContext` errors in `HandleGitlabPAT` to prevent nil-request panics and non-HTTP schemes.
