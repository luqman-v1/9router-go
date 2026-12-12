### fix(updater): stop offering foreign-platform release assets

- `matchReleaseAsset` now returns `""` when the release has no asset naming the running GOOS/GOARCH.
- The tray-companion and checksum/manifest exclusions stay, and the OS/arch match loop is unchanged.
- Regression coverage pins that a release carrying only windows/linux server assets returns no installable URL for freebsd/amd64.