### Fixed

- Require a trustworthy origin in `HandleSAMLACS` and fail closed when SAML `Conditions` timestamps are malformed or `NotOnOrAfter` is omitted (stricter than optional SAML Core `NotOnOrAfter`, so IdPs omitting it are rejected).
