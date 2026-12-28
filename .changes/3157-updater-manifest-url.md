### fix(updater): drop version.json downloadUrl so pre-1.9.22 clients resolve the release asset

- `version.json` named the release PAGE (`…/releases/latest`); clients older than 1.9.22 keep a manifest-supplied `downloadUrl` verbatim when the release feed fills the digest, so they downloaded the page HTML and refused every update with `SHA256 mismatch` (#3153).
- The manifest no longer carries `downloadUrl`; pre-1.9.22 clients take both the platform asset URL and the digest from the Releases API fallback, and 1.9.22+ already resolves the asset URL the same way. A regression test pins the manifest shape.
