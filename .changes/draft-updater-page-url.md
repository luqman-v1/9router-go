### fix(updater): install the feed's asset URL when the manifest pins a release page

- `version.json` names the release PAGE (`…/releases/latest`), so a manifest-pinned update kept that page URL while borrowing the release feed's asset digest — the updater then hashed the page's HTML against the binary digest and refused every update with `SHA256 mismatch` (#3153).
- The same-version digest fill now takes the feed's platform asset URL alongside the digest, so the verified bytes and the digest come from one source; a manifest that names a real asset URL for the pinned version is unaffected (that path only runs when the manifest carries no digest of its own).
