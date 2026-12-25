SHELL := /bin/bash
BINDIR ?= /usr/bin
FUZZTIME ?= 30s
# DEV=1 builds the Cargo debug profile and passes --dev to install.sh (faster
# compile, slower binaries; for local testing only).
DEV ?= 0
IS_DEV := $(filter 1 true yes on,$(DEV))
RUST_BUILD_FLAGS := $(if $(IS_DEV),,--release)
INSTALL_DEV_FLAG := $(if $(IS_DEV),--dev,)

.PHONY: all build dev core rust test test-go test-race test-rust test-scripts test-bump test-e2e test-core-e2e test-xray test-fuzz test-ppa lint lint-shell version-check docs-check fmt integration docs install install-dev clean coverage package-aur package-aur-bin package-ppa hooks check audit vuln tidy-check actionlint

all: build

# Build both binaries into their default locations (not installed).
build: core rust

# Faster development build (Cargo debug profile).
dev:
	$(MAKE) DEV=1 build

core:
	cd core/core && go build -o whoisthat-core

rust:
	cargo build $(RUST_BUILD_FLAGS) --locked

test: test-go test-rust test-scripts

test-go:
	cd core/core && go test ./...

# Needs cgo/gcc, so it is kept out of `test` for minimal build images.
test-race:
	cd core/core && go test -race ./...

test-rust:
	cargo test --locked

# Every scripts/*.test.sh plus the init-detection check. ipc-e2e needs built
# binaries, so it runs through `make test-e2e` instead.
test-scripts:
	./scripts/run-tests.sh

# Release-driver tests in throwaway clones with a fake gh.
test-bump:
	./scripts/bump.test.sh

# Install the tracked git hooks (blocking pre-commit/pre-push). Opt-in per clone.
hooks:
	git config core.hooksPath .githooks
	@echo "hooks installed: git config core.hooksPath .githooks"

# Fast host-safe aggregate: lint + shell lint + unit/script tests.
# Deliberately excludes e2e/integration/test-xray: those spawn a real core
# and on a development host can collide with a running host core (the
# canonical /run/whoisthat/<uid> wins over XDG_RUNTIME_DIR). Run those in CI
# or a clean container instead.
check: lint lint-shell test

# Vulnerability audits, same pins as CI. Network access required.
audit:
	@command -v cargo-audit >/dev/null 2>&1 || { echo "cargo-audit not installed (CI pins cargo-audit 0.22.2; cargo install cargo-audit --locked --version 0.22.2)"; exit 1; }
	cargo audit

vuln:
	cd core/core && go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...

tidy-check:
	cd core/core && go mod tidy -diff

actionlint:
	go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12

package-%:
	./scripts/package.sh $*

# IPC smoke test: a real core in a temp XDG sandbox, read back through the CLI.
# Needs both binaries built (`make core` and `cargo build`).
test-e2e:
	./scripts/ipc-e2e.test.sh

test-core-e2e:
	python3 scripts/standalone-core-e2e.py

# Validate finalmask, TUN MTU and WARP configs with the pinned Xray binary.
# WARP check requires PinnedVersion via WHOISTHAT_XRAY_BIN (or managed runtime)
# and fails on a missing/mismatched binary (WHOISTHAT_XRAY_REQUIRE_PIN=1).
test-xray:
	@cd core/core && \
	XRAY_BIN="$${WHOISTHAT_XRAY_BIN:-}"; \
	if [ -z "$$XRAY_BIN" ]; then XRAY_BIN="$$(ls -d "$$HOME"/.local/share/whoisthat/runtimes/xray/v*/xray 2>/dev/null | sort -V | tail -1)"; fi; \
	if [ -z "$$XRAY_BIN" ]; then XRAY_BIN="$$(command -v xray || true)"; fi; \
	WHOISTHAT_XRAY_BIN="$$XRAY_BIN" WHOISTHAT_XRAY_REQUIRE_PIN=1 go test ./lib/xrayjson -run 'TestFinalmaskConfigsWithXray|TestTunInboundMTUWithXray|TestWarpConfigWithXray' -count=1 -v

# Coverage report with the same line floors as CI.
# Requires: rustup component add llvm-tools-preview && cargo install cargo-llvm-cov
coverage:
	cargo llvm-cov --locked --lcov --output-path lcov.info --fail-under-lines 39
	cd core/core && go test -coverprofile=cover.out ./... && go tool cover -func=cover.out | awk '/^total:/{gsub(/%/,"",$$3); if ($$3+0 < 55) { print "coverage " $$3 "% below 55%"; exit 1 } else { print "go coverage: " $$3 "%" }}'

# Fuzz the untrusted-input parsers; each target needs its own invocation.
test-fuzz:
	cd core/core && go test -run '^$$' -fuzz=FuzzParseUri -fuzztime=$(FUZZTIME) ./lib/parser
	cd core/core && go test -run '^$$' -fuzz=FuzzParseLink -fuzztime=$(FUZZTIME) ./lib/happ
	cd core/core && go test -run '^$$' -fuzz=FuzzParse -fuzztime=$(FUZZTIME) ./lib/xrayjson
	cd core/core && go test -run '^$$' -fuzz=FuzzParseWarpConfig -fuzztime=$(FUZZTIME) ./lib/warp

# Privileged TUN/firewall scenarios in a throwaway network namespace.
# Requires root (or CAP_NET_ADMIN) and is intentionally not part of `make test`.
# The script re-executes itself through sudo.
integration:
	./scripts/netns-test.sh

# Build a PPA source package and check the .deb contents (needs dpkg-dev).
test-ppa:
	./scripts/ppa-smoke.sh

lint: version-check docs-check
	cargo fmt --all --check
	cargo clippy --all-targets --no-deps --locked -- -D warnings
	cd core/core && go vet ./...
	gofmt -l core/core | (! grep .)
	./scripts/check-swallowed-errors.sh

# shellcheck over every tracked shell script. Needs shellcheck installed.
lint-shell:
	./scripts/lint-shell.sh

# Docs must not drift from the code (IPC, config keys, CLI, links, versions).
docs-check:
	./scripts/check-docs.sh

# Every version mirror must agree with its source of truth (Cargo.toml,
# version.go, protocol.txt, PKGBUILD). Also gates release tags.
version-check:
	./scripts/check-versions.sh

fmt:
	cargo fmt --all
	cd core/core && gofmt -w .

docs:
	npm run docs:build

# Delegate to install.sh --local: it builds from this tree and owns the
# full install set (helpers, desktop entries, completions, man page),
# package-ownership guards, capabilities and legacy cleanup. The old
# partial copy here could leave a half-installed system and overwrite
# package-owned files. (BINDIR overrides are intentionally gone.)
install:
	@if [ "$$(id -u)" = "0" ]; then \
		echo "Run 'make install' without sudo: the build needs your rustup toolchain."; \
		echo "It will ask for sudo only for the install steps."; \
		exit 1; \
	fi
	./install.sh --local $(INSTALL_DEV_FLAG)

# Faster development install (Cargo debug profile; for local testing).
install-dev:
	$(MAKE) DEV=1 install

clean:
	cargo clean
	rm -f core/core/whoisthat-core
