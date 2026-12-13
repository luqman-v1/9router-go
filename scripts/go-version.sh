#!/usr/bin/env bash
# Single source of truth for the Go toolchain version: the `toolchain`
# directive in go.mod. CI (.github/actions/setup-go-pinned), the Dockerfile
# build and the Makefile all read the version from there, so bumping the
# toolchain means editing go.mod only.
#
# actions/setup-go's `go-version-file: go.mod` cannot be used for this: it
# parses only the `go 1.27` language directive (regex ^go (\d+(\.\d+)*) in
# actions/setup-go v5 installer.ts) and would float to the newest 1.27.x
# patch instead of the pinned toolchain.
set -euo pipefail

cd "$(dirname "$0")/.."

version="$(sed -n 's/^toolchain go//p' go.mod | head -n 1)"
if [ -z "$version" ]; then
  echo "go-version.sh: no 'toolchain go<version>' directive in go.mod" >&2
  exit 1
fi
printf '%s\n' "$version"
