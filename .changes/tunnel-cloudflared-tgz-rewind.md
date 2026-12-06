### Fixed

- Keep the temporary `.tgz` archive open until `Seek` and `gzip.NewReader` finish in `downloadAndExtract`, fixing unconditional `file already closed` failures on macOS `cloudflared` downloads.
