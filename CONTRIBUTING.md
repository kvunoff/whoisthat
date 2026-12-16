# Contributing to WhoisThat

WhoisThat is a terminal VPN/proxy client for Linux: a Rust TUI/CLI
(`whoisthat`) and a Go daemon (`whoisthat-core`) talking over a JSON IPC
contract, with a pinned Xray runtime. The Go core is a standalone project:
it owns profiles, subscriptions, routing, TUN, DNS, the kill-switch, the
encrypted database and Xray, and exposes all of it over IPC. Anyone can
build their own client on top of that contract, so **the IPC contract is a
public API** and client UI decisions (setting sections, labels, ordering,
keybindings) never belong in `core/core/**`.

New to the project? Start with the [developer documentation](docs/developers/index.md),
the [repository map](docs/developers/repository.md), and
[Build & Run](docs/developers/build.md).

## Branches, commits, and pull requests

- Non-trivial changes go on a branch; never commit directly to `main`.
  Names: `feat/<topic>`, `fix/<topic>`, `docs/<topic>`, `build/<topic>`,
  `test/<topic>`.
- Commit subjects and PR titles follow
  [Conventional Commits](https://www.conventionalcommits.org):
  `feat(core): …`, `fix(tui): …`, `docs: …`, `build: …`, `test: …`,
  `style: …`.
  One commit per logical change; keep refactors separate from behavior
  changes. PR titles are checked in CI; commit subjects inside the PR are
  expected to follow the same style. Release commits (`vX.Y.Z: …`) are
  created by the release script and are the one exception.
- Documentation ships in the same PR as the behavior it describes. Docs are
  a contract (see [Documentation Guide](docs/developers/documentation.md)):
  one canonical owner page per fact, valid frontmatter, updated sidebar and
  content map when pages move, redirects for moved or removed pages. If a
  code PR genuinely needs no docs change, add the `no-docs` label and explain
  why in the Evidence section.
- Every PR must carry one release label: `bug`, `enhancement`, `documentation`,
  `dependencies`, `internal`, or `ignore-for-release`. The `PR labels`
  workflow derives a label from the Conventional Commit title/paths when none
  is present; `PR / labels` fails the PR until a release label exists.
- Merges are **rebase only** (`gh pr merge <number> --rebase`). Squash
  merges and merge commits are disabled in this repository, and merged
  head branches are deleted automatically.
- Fill in the PR template honestly, including the Evidence section: what
  you ran, and what you did not run and why.

### Administrative branches and protection

`main` requires the full CI suite (see `make lint` / `make test` below) and
a linear history. Force-pushes and deletions are disabled, including for
the maintainer, with one documented exception: the release commit is
pushed directly to `main` by `scripts/bump.sh` (see Releases). That script
runs the local checks and requires the maintainer's explicit confirmation.

## Development setup

Requirements: **Rust 1.88+** and the Go version from `core/core/go.mod`.

```bash
# Build both binaries into their default locations
make build

# Fast host-safe aggregate: lint + shell lint + unit/script tests.
# Deliberately excludes e2e suites that spawn a real core.
make check
```

`make check` is the local gate that mirrors the fast parts of CI. The e2e
suites (`make test-e2e`, `make test-core-e2e`, `make test-xray`,
`make integration`) start real daemons, touch firewall state, or need
root/network namespaces. Run them in CI or in a clean container/VM, not on
a development host with a live core: the canonical runtime directory
(`/run/whoisthat/<uid>`) takes precedence over `XDG_RUNTIME_DIR`, so a
second core can collide with or write into the host runtime. Manually
running `make test-e2e` refuses to start in that situation.

For TUN mode during development, the core must be staged root-owned and
your user authorized — see [Build & Run](docs/developers/build.md). Every
rebuild of the core loses its file capabilities (new inode), so restage
after each build.

Optional but recommended: install the tracked git hooks:

```bash
make hooks   # git config core.hooksPath .githooks
```

The hooks are blocking (fast pre-commit checks, `make check` before push).
Bypass with `git -n push` only when you accept that CI becomes the first
real gate.

## Before opening a pull request

```bash
make lint          # fmt, clippy, go vet, gofmt, swallowed errors, versions, docs
make test          # Go, Rust, every scripts/*.test.sh
make check         # the fast aggregate (lint + shell lint + test)
```

Plus the targets relevant to your change where applicable: `make test-e2e`,
`make integration`, `make test-race`, `make coverage`, `make test-bump`.
Security-sensitive changes (capabilities, authorization, TUN, firewall,
IPC authentication, packaging) additionally need container or VM
verification; record what was actually verified and what was not in the
PR Evidence section.

## IPC compatibility

Keep the contract in sync: `core/core/structs/` and
`src/core_client/protocol.rs` (plus `core/core/commands/` ↔
`src/core_client/commands.rs`). CI fails on drift.

- Additive optional fields are fine if old peers can ignore them: Rust
  fields need `default`, Go fields need `omitzero`.
- Breaking changes bump the protocol epoch (`protocol.txt` and its Rust
  mirror) in the same change and ship through a bundle release.
- Never probe the core version by executing `whoisthat-core`; the only
  supported probe is the IPC `application-state` handshake.

## Releases

Releases are maintainer production actions and are never created by hand:

- Versions are written only by `scripts/check-versions.sh --set`, driven by
  `scripts/bump.sh`. Never edit a version mirror manually and never create
  tags or GitHub releases yourself.
- Two independently versioned components share every release cycle:
  the TUI/bundle is tagged `vX.Y.Z` only (there is no `tui-v*`), and the
  core additionally gets a `core-vX.Y.Z` marker on the same commit. Every
  core update ships inside a new `v*` bundle; `pkgrel` stays 1 in this
  repository, and published tags and release assets are immutable.
- `bump.sh --kind` selects the release shape (`tui`, `core`, `core-bundle`,
  `protocol`, `packaging`); start from `./scripts/bump.sh --dry-run` for the
  versions, commit, tags, and draft releases it would create, and get the
  maintainer's explicit confirmation before `--push`.
- CI (`release.yml`) builds the tagged commit (static musl amd64/arm64,
  `.deb`/`.rpm`, AUR source/bin, PPA), publishes `core-v*` before `v*`,
  marks `v*` Latest, and smoke-tests the real installer. The standalone
  core archive from a `core-v*` release installs with its own
  `install-core`.

See [Releasing](docs/developers/releasing.md) for the full procedure.
The pinned Xray version is changed manually by the maintainer (never
automatically): it is a deliberate, human-reviewed decision per release.

## Security reports and secrets

- Never attach or paste `db.key`, the encrypted database, subscription
  URLs/tokens, raw profile URIs, HWIDs, keys, or unredacted doctor output.
  Report vulnerabilities privately per [SECURITY.md](SECURITY.md); do not
  open a public issue with sensitive details.
- Examples in code, tests, docs and PRs must be synthetic (fake tokens,
  `example.com` hosts, placeholder IDs) — never real personal data.
- Privileged children (`sh`, `ip`, `nft`, Xray) must resolve to root-owned
  files; do not reintroduce PATH lookups for them. A core holding
  `CAP_NET_ADMIN` requires the root-owned allowlist in
  `/etc/whoisthat/authorized.d/` and the host-wide lock; do not weaken
  that path. See [Security & Cryptography](docs/architecture/security.md).
- Keep personal tooling (local agent configuration, plans, release drafts)
  out of git: it lives in the machine-local git exclude, and CI rejects
  tracked personal files. Repository `.gitignore` covers only build
  artifacts and local workspace state.

## See also

- [Documentation Guide](docs/developers/documentation.md)
- [Repository Map](docs/developers/repository.md)
- [Build & Run](docs/developers/build.md)
- [Testing](docs/developers/testing.md)
- [Releasing](docs/developers/releasing.md)
