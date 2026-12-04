### Fixed

- Require a trustworthy origin in `HandleSAMLACS`, read `InResponseTo` from the validated SAML subtree, and fail closed when SAML `Conditions` timestamps are missing or malformed.
