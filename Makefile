BINARY_SUFFIX := $(if $(findstring Windows_NT,$(OS)),.exe,)
BINARY_NAME := 9router-go$(BINARY_SUFFIX)
# A bare `make` builds the binary and stops there — it never runs the server.
# `run`/`dev` are explicit, separate goals on purpose.
.DEFAULT_GOAL := build
# Central version — single source: VERSION file, fallback to version.json, then git.
#
# Read through $(file <VERSION) rather than $(shell cat VERSION 2>/dev/null):
# under cmd.exe the POSIX /dev/null redirect does not exist, the shell call
# failed, and VERSION silently expanded to empty — which embedded an empty
# -X CurrentVersion into the binary.
VERSION ?= $(strip $(file <VERSION))
ifeq ($(VERSION),)
VERSION := $(strip $(shell cat version.json 2>/dev/null | grep -o '"latestVersion": *"[^"]*"' | cut -d'"' -f4))
endif
ifeq ($(VERSION),)
VERSION := $(strip $(shell git describe --tags --always 2>/dev/null))
endif
ifeq ($(VERSION),)
VERSION := 1.0.0
endif
# GO_VERSION is the pinned Go toolchain, single source: the `toolchain`
# directive in go.mod, read by scripts/go-version.sh. Only the Docker targets
# consume it; the native build resolves the same pin through GOTOOLCHAIN.
# `docker compose up` without this env var set would build with an empty
# GO_VERSION, so the `docker` target exports it itself.
GO_VERSION ?= $(strip $(shell bash scripts/go-version.sh 2>/dev/null))
# STABLE_VERSION is the release the documentation describes, which is not the
# same thing as the build being developed. VERSION carries the experimental line
# (1.9.15-exp.16); version.json carries the release `9router-go update`
# advertises, which for that build is still the last stable one. The wiki is
# built from this, so its footer and its "new" badges answer "which release do
# these docs describe?" rather than "which binary was compiled?".
STABLE_VERSION ?= $(strip $(shell cat version.json 2>/dev/null | grep -o '"latestVersion": *"[^"]*"' | cut -d'"' -f4))
ifeq ($(STABLE_VERSION),)
STABLE_VERSION := $(VERSION)
endif
# On Windows (cmd.exe), invoking `./$(BINARY_NAME)` fails with "'.' is not recognized".
# On macOS/Linux, `.` is not on PATH, so a bare command fails with "command not found".
ifeq ($(findstring Windows_NT,$(OS)),Windows_NT)
BINARY := $(BINARY_NAME)
else
BINARY := ./$(BINARY_NAME)
endif

# DATA_DIR stays empty unless the caller overrides it, so the binary applies its
# own per-platform default (%APPDATA%\9router on Windows, ~/.9router elsewhere).
# Do NOT default to $(HOME)/.9router: GNU Make on native Windows expands $(HOME)
# to empty, which resolved to a literal "/.9router" -> C:/Program Files/Git/.9router,
# so every launch wrote a throwaway DB and 401'd on every dashboard call.
DATA_DIR ?=
RTK ?=
CAVEMAN ?=
PONYTAIL ?=
AUTO_UPDATE ?= false

# Double quotes, not single: cmd.exe treats ' as a literal character, so the
# single-quoted form passed a quoted symbol name straight to the linker.
LDFLAGS := -s -w -X "9router/proxy/internal/updater.CurrentVersion=$(VERSION)"

# Portability contract (§4.F): every target builds with cgo disabled, so the
# release stays one pure-Go binary per platform. Leaving CGO_ENABLED at its
# implicit "1 when a C compiler is installed" is not harmless: the gcc-compiled
# runtime/cgo shims inherit the build host's -march, and a build made on a
# modern runner emitted AVX in x_cgo_getstackbound. That binary dies with
# SIGILL before main() on Celeron/Pentium-class x86-64 CPUs (e.g. N4000), which
# have SSE4.2 but no AVX. GOAMD64=v1 pins the Go half to the same baseline;
# CGO_ENABLED=0 removes the C half entirely. Both stay overridable for anyone
# who explicitly asks for cgo.
CGO_ENABLED ?= 0
GOAMD64 ?= v1
export CGO_ENABLED
export GOAMD64

.PHONY: build run dev version update test test-short test-live test-integration vet vet-integration bench bench-go cross cross-check dep-check mitm-enable mitm-disable mitm-status docker docker-build clean help web-build web-dev changelog-merge audit-file-size sanitation

## web-build — build frontend static assets (Svelte/Vite) into web/dist
#
# The freshness decision lives in web/scripts/web-build.ts, which fingerprints
# every frontend build input (web/src, web/public, package.json, bun.lock, the
# tsconfigs, vite.config.ts) and rebuilds when that fingerprint changes. The
# old guard — rebuild only when web/dist/index.html was missing — skipped every
# rebuild on a machine that already had a dist, so pulling main embedded a stale
# SPA in the binary until someone remembered FORCE=1.
#
# Shell-agnostic on purpose: this recipe runs under /bin/sh (Git Bash, CI) or
# cmd.exe (a plain Windows prompt). A POSIX `[ -nt x ]` comparison dies under
# cmd and is unreliable across filesystems anyway, so it is delegated to Bun,
# which is already a prerequisite of every path through this target.
web-build:
	@bun web/scripts/web-build.ts

## build — compile binary with version embedding
build: web-build
	go build -ldflags="$(LDFLAGS)" -o $(BINARY_NAME) ./cmd/9router-go/
	go build -ldflags="$(LDFLAGS)" -o opencode-go$(BINARY_SUFFIX) ./cmd/9router-go/

# `PORT=20130 ./9router-go` is POSIX env-assignment prefix syntax. cmd.exe does
# not parse it: it tried to execute a program literally named "PORT" and failed
# with "'PORT' is not recognized as an internal or external command". GNU Make's
# export directive is portable, so use it and drop the prefix entirely.
#
# Guard on origin so a bare `make run` does not shadow the config with the
# Makefile default: a `?=` default has origin "file", while a value coming from
# the environment or the command line has origin "environment"/"command line".
# Anything the operator set still reaches the binary; only the unset case is
# skipped, leaving the binary to read .env (viper) on its own.
ifneq ($(origin PORT),file)
export PORT
endif
ifneq ($(origin DATA_DIR),file)
export DATA_DIR
endif
ifneq ($(origin RTK),file)
export RTK
endif
ifneq ($(origin CAVEMAN),file)
export CAVEMAN
endif
ifneq ($(origin PONYTAIL),file)
export PONYTAIL
endif

## run — start proxy (PORT=20130)
run: build
	$(BINARY) $(if $(RTK),--rtk=$(RTK)) $(if $(CAVEMAN),--caveman=$(CAVEMAN)) $(if $(PONYTAIL),--ponytail=$(PONYTAIL)) --auto-update=$(AUTO_UPDATE)

## dev — start with go run (auto-rebuild)
dev:
	go run -ldflags="$(LDFLAGS)" ./cmd/9router-go/ $(if $(RTK),--rtk=$(RTK)) $(if $(CAVEMAN),--caveman=$(CAVEMAN)) $(if $(PONYTAIL),--ponytail=$(PONYTAIL)) --auto-update=$(AUTO_UPDATE)

## web-dev — Vite dev server (HMR) on :5173, API proxied to Go :20130. FE changes hot-reload without rebuilding the binary.
web-dev:
	cd web && bun run dev

## version — display binary version info
version: build
	$(BINARY) version

## update — check and install binary self-update
update: build
	$(BINARY) update

# changelog-merge — fold the pending .changes/ fragments into CHANGELOG.md
#
# Release-time only. CHANGELOG.md is written by exactly this step and by nothing
# else, which is the whole point: while every PR edited the top of
# `## [Unreleased]`, any two PRs landing in the same window collided there, and
# GitHub's web merge ignores .gitattributes merge drivers so no setting could
# have merged them. A per-PR fragment is a unique file and cannot collide.
#
# Run it once per release, after `scripts/bump-version.sh` has established the
# tag. TAG is required — without it the fragments would be filed under a heading
# release.yml's awk cannot find, and the release page would fall back to raw
# commit subjects.
## changelog-merge — file .changes/ fragments into CHANGELOG.md under TAG
changelog-merge:
	@test -n "$(TAG)" || { echo "TAG is required: make changelog-merge TAG=v1.9.11"; exit 1; }
	go run ./cmd/changelog-merge --tag $(TAG)

# release is the whole manual flow in one command: bump-version.sh folds the
# version into VERSION/updater.go (+ version.json for stable), changelog-merge
# files the pending fragments, then it commits "chore: bump to <ver>", tags and
# pushes. release.yml validates tag ↔ VERSION on the pushed tag, so pushing the
# tag last (which release.sh does) is what keeps the gate green.
## release — one-command release: bump + changelog + commit + tag + push (VER=required)
release:
	@test -n "$(VER)" || { echo "VER is required: make release VER=1.9.16-exp.3"; exit 1; }
	./scripts/release.sh $(VER)

## test — run all unit tests
test:
	go test ./... -v

## test-short — run tests (quiet)
test-short:
	go test ./...

# test-race runs the full ./... sweep — the push/nightly form of CI's Race
# detector job (20m timeout to match the per-package ceiling CI uses there).
# On a PR, CI races only the packages the PR changes, so this target is the
# one to run when a change's blast radius is in doubt. -race needs cgo, so
# it stays out of `test` and `test-short`: a toolchain without a C compiler
# would otherwise fail there with a confusing build error rather than a
# clear "this target needs cgo". The live upstream tests are opt-in and
# stay skipped.
## test-race — run all unit tests under the race detector
test-race:
	go test -race -count=1 -timeout 20m ./...

# Live upstream tests hit real providers with your own credentials from
# ~/.9router/db/data.sqlite. They are skipped everywhere else on purpose: the
# free-tier models these cover (oc/space-bunny-free, muse-spark-*-contributor-free)
# are rate limited per IP and shared with other users, so a run that passes today
# can fail tomorrow for reasons unrelated to this gateway. CI never sets the
# variable, which keeps `go test ./...` hermetic.
#
# Any status that means "not right now" upstream (429/403/402/502/503/504) is
# reported as a skip carrying the provider's body, not a failure. A 400 or 500
# still fails, because those are this gateway's fault.
#
# Verify a provider before trusting it: an expired OAuth token or a connection
# left inactive will make every test skip for the wrong reason.
## test-live — run the live upstream tests against real providers (local only)
test-live:
	9ROUTER_LIVE_TESTS=1 go test -count=1 -v ./internal/handlers/chat/ -run 'Live|MuseSpark'

## vet-svelte — svelte-check ratchet: blocks unresolved identifiers, pins type debt
vet-svelte:
	cd web && bun install --frozen-lockfile && bun run ratchet:svelte

# The integration suite imports internal/app -> internal/handlers -> web, and
# web/embed.go embeds web/dist at compile time. web-build is a no-op once the
# SPA has been built, so this costs nothing on a warm tree.
## test-integration — run the feature-level integration suite (real router, real DB, fake upstreams)
test-integration: web-build
	go test -tags=integration -race -count=1 ./internal/integration/... -v

## vet-integration — vet the integration suite, which the untagged `vet` target skips
vet-integration: web-build
	go vet -tags=integration ./internal/integration/...

## vet — run go vet static analysis (local quick check; CI's lint job runs govet via golangci-lint, and the `test` job has no separate vet step)
vet:
	go vet ./...

## bench — run bash comparison benchmark
bench: build
	bash benchmark/run_comparison.sh

## bench-go — run native Go high-throughput benchmark
bench-go:
	go run ./benchmark/runner.go

## cross — cross-compile Linux/macOS/Windows release binaries
#
# `GOOS=linux GOARCH=amd64 go build` is a POSIX env-assignment prefix, and
# cmd.exe chokes on it the same way it choked on `PORT=20130 ./9router-go`.
# Instead the per-target OS/ARCH go through `export`, which is a Make directive
# and therefore identical under sh and cmd. The export is scoped to cross-one
# so an empty GOARCH can never leak into the normal build target.
CROSS_TARGETS := linux-amd64 linux-arm64 darwin-amd64 darwin-arm64 windows-amd64 android-arm64

ifneq ($(filter cross-one cross-tray-one,$(MAKECMDGOALS)),)
export GOOS := $(CROSS_OS)
export GOARCH := $(CROSS_ARCH)
endif

CROSS_BIN := 9router-go

cross-linux-amd64:
	@$(MAKE) --no-print-directory cross-one CROSS_OS=linux CROSS_ARCH=amd64 OUT=$(CROSS_BIN)-linux-amd64

# Explicit no-AVX asset for x86-64 CPUs that stop at SSE4.2 (Celeron/Pentium
# N-series, older Atom, some VMs). It is built by the same cross-one recipe and
# therefore carries the same CGO_ENABLED=0/GOAMD64=v1 settings as every other
# target, which makes it byte-identical to 9router-go-linux-amd64 today. The
# separate name is the point: install.sh picks an asset by name, so an operator
# on an affected CPU has a stable thing to ask for, and a future build change
# cannot silently drop the baseline guarantee for them.
cross-linux-amd64-noavx:
	@$(MAKE) --no-print-directory cross-one CROSS_OS=linux CROSS_ARCH=amd64 OUT=$(CROSS_BIN)-linux-amd64-noavx

cross-linux-arm64:
	@$(MAKE) --no-print-directory cross-one CROSS_OS=linux CROSS_ARCH=arm64 OUT=$(CROSS_BIN)-linux-arm64

cross-darwin-amd64:
	@$(MAKE) --no-print-directory cross-one CROSS_OS=darwin CROSS_ARCH=amd64 OUT=$(CROSS_BIN)-darwin-amd64

cross-darwin-arm64:
	@$(MAKE) --no-print-directory cross-one CROSS_OS=darwin CROSS_ARCH=arm64 OUT=$(CROSS_BIN)-darwin-arm64

cross-windows-amd64:
	@$(MAKE) --no-print-directory cross-one CROSS_OS=windows CROSS_ARCH=amd64 OUT=$(CROSS_BIN)-windows-amd64.exe
	@$(MAKE) --no-print-directory cross-tray-one CROSS_OS=windows CROSS_ARCH=amd64 OUT=$(CROSS_BIN)-tray-windows-amd64.exe

# The Android build of the same binary, which the APK bundles as lib9router.so
# and — this is why it is a release asset — what the app's in-place gateway
# updater downloads when a new gateway must ship without a new APK.
#
# It is not a platform Go treats like the others: no os/user, no /etc lookups,
# and no NDK here because the only ABI published is arm64, which needs no
# external linker. The name has to stay `9router-go-android-arm64`; the app
# matches the release asset by that exact string.
#
# WHAT AN ANDROID GATEWAY CANNOT DO ON ITS OWN: it cannot reach the network
# without DNS. There is no /etc/resolv.conf on Android, so the pure Go resolver
# falls back to [::1]:53 and every outbound call fails with "connection
# refused" — which reads as a provider outage. The app therefore sets
# DNS_SERVERS (from the active network's link properties) when it spawns this
# binary. A gateway started any other way on Android will serve locally and
# fail every upstream request.
cross-android-arm64:
	@$(MAKE) --no-print-directory cross-one CROSS_OS=android CROSS_ARCH=arm64 OUT=$(CROSS_BIN)-android-arm64

CROSS_BUILD_TARGETS := cross-linux-amd64 cross-linux-amd64-noavx cross-linux-arm64 cross-darwin-amd64 cross-darwin-arm64 cross-windows-amd64 cross-android-arm64

# How many release targets are built at once.
#
# `make -j` with no number means "as many as there are", which on a 4-core box
# ran seven `go build` invocations, each spawning up to four compiler processes
# — roughly 28 processes competing for 4 cores and 11 GB of RAM, with swap
# pressure. Measured on the reference dev box from a cold build cache:
# unbounded took 18m06s, `-j4` took 14m20s, `-j2` took 16m45s. The bound is
# what makes the build faster, not slower.
#
# It can still be raised on a machine that has the cores: `make -j8 cross`.
CROSS_JOBS ?= 4

cross: web-build
	@$(MAKE) -j$(CROSS_JOBS) $(CROSS_BUILD_TARGETS)
	@ls -lh $(CROSS_BIN)-*
	@(sha256sum $(CROSS_BIN)-* || shasum -a 256 $(CROSS_BIN)-*) > SHA256SUMS.txt
	@cat SHA256SUMS.txt

## cross-check — compile the WHOLE MODULE for every CROSS_TARGETS pair, cgo off
#
# This is the portability gate of §4.F condition 1: the guarantee is per
# package, not per binary. `make cross` links only ./cmd/9router-go/, so a
# package the release binary does not import (cmd/9router-tray, internal/tray,
# internal/dbtest, tools/sitegen, ...) is never compiled for a foreign target
# by it. `go build -o /dev/null ./...` compiles every package in the module for
# that target and fails on the first one that does not compile.
#
# It needs web/dist to exist (`make web-build`), because web/embed.go is a
# //go:embed all:dist directive.
#
# This is CI's job on every PR (the `portability` job, parallel with `cross`), not a local development step
# (AGENTS.md §4.I): every distinct GOOS/GOARCH recompiles the 692-package
# dependency closure from scratch, because Go's build cache is keyed per target.
# Run it locally only when a go.mod change makes the portability answer change
# what you write.
cross-check: web-build
	@for pair in $(CROSS_TARGETS); do \
		os=$${pair%-*}; arch=$${pair#*-}; \
		printf '%-16s' "$$os/$$arch"; \
		if CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch GOAMD64=v1 \
			go build -o /dev/null ./... ; then \
			echo "OK"; \
		else \
			echo "FAIL"; exit 1; \
		fi; \
	done

## dep-check — fast, compile-free portability pre-flight for a dependency change
#
# This is what you run locally when you change go.mod. It answers the one
# question a new dependency can break, in seconds, without compiling a single
# package:
#
#   Does every package of this module still resolve for every target?
#
# `go list` evaluates the build constraints per GOOS/GOARCH. A package with no
# files for that target fails the check with "build constraints exclude all Go
# files". That is the shape of both breakages a dependency can introduce:
#
#   - a package that only ships files for some platforms (x_linux.go only),
#   - a package that needs cgo and has no `!cgo` stub — with CGO_ENABLED=0 a
#     cgo-only package has no files for the target at all.
#
# A cgo package that DOES have a `!cgo` stub is portable by design and is
# correctly not reported.
#
# The package list is built with CGO_ENABLED=1 on purpose: with cgo disabled,
# `go list` itself drops a cgo-only package from the list, and the check
# would never look at it.
#
# Because this is compile-free, it costs seconds instead of the 10-18 minutes
# `make cross-check` spends recompiling the 692-package closure for every
# target (AGENTS.md §4.I). What it does NOT prove is that the code compiles —
# a type error or an incompatible API is invisible to it. That is what CI's
# `cross` job proves, on the PR that introduces the change.
#
# It needs web/dist to exist (`make web-build`), because web/embed.go is a
# //go:embed all:dist directive.
dep-check: web-build
	@set -e; \
	pkgs=$$(CGO_ENABLED=1 go list -f '{{.Dir}}' ./... | sed "s|^$$(pwd)/|./|"); \
	for pair in $(CROSS_TARGETS); do \
		os=$${pair%-*}; arch=$${pair#*-}; \
		printf '%-16s' "$$os/$$arch"; \
		err=$$(CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch GOAMD64=v1 \
			go list $$pkgs 2>&1 >/dev/null | grep -v '^#' | head -2); \
		if [ -n "$$err" ]; then \
			echo "FAIL"; echo "$$err"; exit 1; \
		fi; \
		echo "OK"; \
	done

.PHONY: cross-one cross-tray-one cross-check dep-check $(CROSS_BUILD_TARGETS)
cross-one:
	go build -ldflags="$(LDFLAGS)" -o $(OUT) ./cmd/9router-go/

TRAY_LDFLAGS := $(LDFLAGS)
ifeq ($(CROSS_OS),windows)
TRAY_LDFLAGS += -H=windowsgui
endif

cross-tray-one:
	go build -ldflags="$(TRAY_LDFLAGS)" -o $(OUT) ./cmd/9router-tray/
## mitm-enable — start MITM proxy
mitm-enable: build
	$(BINARY) mitm enable

## mitm-disable — stop MITM proxy
mitm-disable: build
	$(BINARY) mitm disable

## mitm-status — check MITM proxy status
mitm-status: build
	$(BINARY) mitm status

## docker — docker compose up
docker:
	GO_VERSION=$(GO_VERSION) docker compose up -d

## docker-build — build Docker image only
docker-build:
	docker build --build-arg GO_VERSION=$(GO_VERSION) -t $(BINARY_NAME) .


## wiki-build — generate the project page + wiki into _site/
## Two versions are passed on purpose. -version is the build being developed
## (VERSION, an experimental line such as 1.9.15-exp.16); -stable-version is the
## release the docs describe, read from version.json — the manifest `9router-go
## update` advertises, which for an experimental build is still the last stable
## one. Rendering the build instead told readers the docs described a release
## nobody had. The release workflow requires the two to differ.
wiki-build:
	go run ./tools/sitegen -out _site -version "$(VERSION)" -stable-version "$(STABLE_VERSION)"
	@echo "Site written to _site/ — serve with: cd _site && python -m http.server 8000"

## wiki-serve — generate and serve the site locally on :8000
wiki-serve: wiki-build
	cd _site && python -m http.server 8000
## audit-file-size — report code files above THRESHOLD LOC (non-blocking review signal)
audit-file-size:
	@python3 scripts/audit-file-size.py --threshold $(or $(THRESHOLD),500) --exemptions .github/file-size-exemptions.txt

## sanitation — enforce §10 Sanitation Law on the PR diff (poteto-mode + no-comments)
sanitation:
	@scripts/sanitation-check.sh

## clean — remove build artifacts
clean:
	rm -f $(BINARY_NAME) $(BINARY_NAME)-*
	rm -rf web/dist _site dist/ipk dist/ipk-bin

## help — show targets
help:
	@echo "9router-go — Makefile targets:"
	@grep -E '^## ' Makefile | sed 's/## /  make /' | sed 's/ — /  /'
	@echo ""
	@echo "Options:"
	@echo "  make run PORT=3000 VERSION=1.1.0"
	@echo "  make run DATA_DIR=/path/to/data  # optional; default is per-platform"
	@echo "  make run CAVEMAN=true PONYTAIL=true AUTO_UPDATE=true"
	@echo "  make run RTK=false"
	@echo "  make audit-file-size THRESHOLD=500  # non-blocking; >500 is review signal, not forced cut"
