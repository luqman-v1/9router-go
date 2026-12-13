### Go version single-sourced from go.mod

- The `toolchain` directive in `go.mod` is now the only place the Go version is written; bumping Go is a one-line edit there.
- All ten hardcoded `go-version` pins in the workflows now resolve through a composite action that reads that line exactly — including `pg-smoke.yml`, whose `go-version-file: go.mod` previously floated to the newest 1.27.x patch because `actions/setup-go` parses only the `go 1.27` language directive.
- The Dockerfile builder takes the version as a build-arg with no default, supplied by CI, release, and the Makefile from the same source; a bare `docker build` now fails loudly instead of silently floating.
- Fixes drift where the Docker builder was still on `golang:1.27.4-alpine` while everything else pinned 1.27.5.
