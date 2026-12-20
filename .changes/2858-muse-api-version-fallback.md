### Fixed
- Muse requests again carry `x-api-version: 1.0.0` when the provider config's static headers lack it: the fallback keyed on a nil map never fired because the header copy is always non-nil, so Muse Code access-token requests went out without the protocol version. An operator-set `x-api-version` still wins.
- Verified with a focused table test on `museConfig` (nil headers, empty headers, operator override).
