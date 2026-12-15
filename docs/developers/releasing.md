---
title: "Releasing"
description: "Bump versions, build release assets, and understand the CI and packaging workflows."
audience: "developer"
type: "how-to"
---

# Releasing

Releases are driven by `scripts/bump.sh` and the GitHub Actions workflows. Do not edit version mirrors by hand.

## Version bumps and releases

`scripts/bump.sh` turns the release procedure into one validated command. It
never edits version files directly: every write goes through
`scripts/check-versions.sh --set`, which updates all mirrors (Cargo, npm,
PKGBUILD/.SRCINFO, docs) and re-checks them before returning.

Fill the two working texts first (they are gitignored under `.local/bump/`):

```text
.local/bump/commit.md    first non-empty line = commit summary, rest = body
.local/bump/release.md   release notes (bullets or prose)
```

Then run:

| Situation | Command |
| :--- | :--- |
| Major: `0.15.1 → 1.0.0` | `./scripts/bump.sh --kind tui --bump-type 1` |
| Minor: `0.15.1 → 0.16.0` | `./scripts/bump.sh --kind tui --bump-type 2` |
| Patch: `0.15.1 → 0.15.2` | `./scripts/bump.sh --kind tui --bump-type 3` |
| Packaging-only: new patch bundle | `./scripts/bump.sh --kind packaging --bump-type 3` |
| Core fix: new `core-v*` + TUI patch | `./scripts/bump.sh --kind core --bump-type 3` |
| Core + TUI | `./scripts/bump.sh --kind core-bundle --bump-type 3` |
| Breaking IPC | `./scripts/bump.sh --kind protocol --bump-type 3 --protocol 4` |

Add `--dry-run` to print the version diff and the planned commits/tags/releases
without writing anything (it also fails without creating missing text templates),
and `--push` to push `main`/tags and create **draft** GitHub releases. Use
`--kind <kind> --bump-type <N> --skeleton --dry-run` to print a draft notes
skeleton without writing a file. After a successful `--push`, the texts move to
`*.md.backup` and the working files are reset to an empty template.

Published release assets are immutable. Every kind creates new tags; the script
never moves or force-pushes an existing `v*` tag. `core` therefore bumps the TUI
patch too, and `packaging` ships as a new patch bundle.

Safety rules enforced by the script:

- the texts must be filled (the template marker is rejected);
- the tree must already pass `scripts/check-versions.sh`;
- new tags and releases must not exist;
- `kind packaging` refuses `src/**` or `core/core/**` changes since the last tag
  (committed or working-tree) unless `--allow-source` is passed;
- `kind packaging` only accepts patch/pkgrel, `--tui-bump-type` only works with
  `core-bundle`/`protocol`, and `--protocol` rejects leading zeros;
- untracked files are refused unless `--allow-untracked` is passed;
- version files and the index are restored if a bump step fails before
  committing; a tag failure after the commit is reported without a silent
  rollback;
- unless `--fast` is used, the pre-release suite runs `check-docs`,
  swallowed-errors, fmt, clippy with `-D warnings`/`--locked`, locked tests,
  `gofmt`, `go vet`/`build`/`tidy`, Go tests with `-shuffle` (`-race` when cgo is
  available), shellcheck when installed and `git diff --check`.

### Release assets

`bump.sh --push` creates `core-v*` and `v*` as drafts. The `release.yml`
workflow then builds static musl binaries and publishes:

* `v*`: `whoisthat-linux-<arch>.tar.gz` (both binaries, both desktop entries,
  icon and license), `.deb`, `.rpm`, and `SHA256SUMS`;
* `core-v*`: `whoisthat-core-linux-<arch>.tar.gz` and `SHA256SUMS`.

Build provenance is verified for every archive before anything is uploaded or
attached to a published release. Only after every asset is uploaded does CI
publish `core-v*` with `--latest=false` and `v*` last; `v*` is marked Latest only
when it is newer than all published `v*` releases, so an old-tag backfill cannot
steal Latest. `install.sh` resolves `/releases/latest`, so users never see a
release without binaries. Every archive also carries a GitHub build-provenance
attestation (`gh attestation verify --signer-workflow .../release.yml`).

Distribution channels are published next by the `publish-packages` matrix:
`aur` (source), `aur-bin` (prebuilt) and `ppa` (Ubuntu 24.04/26.04). The matrix
downloads the already-published release archives, verifies their `SHA256SUMS`
and attestations, and uses those files for the packages rather than rebuilding
from fresh artifacts. All three go through the same entrypoint:

```bash
./scripts/package.sh <aur|aur-bin|ppa> --tag vX.Y.Z --publish --artifacts DIR
```

Each target defines `prepare`, `build`, `publish` and `verify` in
`scripts/package/<target>.sh`. Without `--publish` the command only builds the
metadata in a temporary directory, so it is safe to run locally. The matrix
needs one `PACKAGING_SSH_KEY` for both AUR and Launchpad SFTP (`AUR_SSH_KEY` is
accepted as a legacy fallback) and `LAUNCHPAD_GPG_KEY` /
`LAUNCHPAD_GPG_PASSPHRASE` (plus optional `LAUNCHPAD_GPG_KEYID`) for the PPA.
Launchpad requires a GPG-signed upload even over SFTP, so the SSH key cannot
replace the GPG key. The first push of each AUR package creates the package
base. `LAUNCHPAD_USER` and `LAUNCHPAD_PPA` default to `kvunoff` and
`whoisthat`. A manual `workflow_dispatch` can pass `series` (for example
`resolute`) to upload only that PPA series; an empty value means
`noble,resolute`. AUR packaging refuses to downgrade a live package unless
`--allow-downgrade` is passed (CI never passes it). The PPA `.orig.tar.gz` is
built deterministically so `--deb-rev` retries are byte-identical.

`release.yml` can also be dispatched manually with a tag. It checks out that
tag (never the branch) and refuses unless `check-versions.sh --tag <tag>`
confirms the version files match. Asset verification expects the current release
asset layout (bundle archives, `.deb`/`.rpm`, core archives where the tag has a
`core-v*` marker); very old tags without those assets are rejected rather than
silently ignored. The `packages` input defaults to `none`: a manual dispatch
verifies/backfills release assets only and skips AUR/PPA publication unless you
explicitly choose `aur`, `aur-bin`, `ppa` or `all`.
Published assets are immutable: a dispatch attaches only missing assets and
never overwrites an existing one, then rebuilds `SHA256SUMS` from the release
contents so `install.sh` still verifies. Archives are not byte-reproducible
(tar/gzip and deb/rpm embed build timestamps), so content is not hash-compared.
The final `check-published-channels.sh` verifies release assets/checksums,
GitHub Latest (always the newest `v*`, not necessarily the dispatched tag) and
only the AUR repositories that were actually published.

---

## CI/CD workflows

Continuous integration is handled via GitHub Actions in `.github/workflows/`:

* **`ci.yml`**: Runs on pushes to `main` and on pull requests (including
  stacked PRs targeting another feature branch). The jobs are independent
  and cover Rust lint and tests, Go lint, tests, vulnerabilities and fuzzing,
  shell and workflow linting, script tests, packaging, docs, the static musl
  build, and the IPC and netns end-to-end suites. The per-job breakdown and the
  coverage floors live in [Testing](/developers/testing).
* **`security.yml`**: Runs weekly and on demand: `cargo audit`, `govulncheck`
  and a longer fuzzing run, so an advisory published after a merge is caught.
* **`release.yml`**: Triggers on every `v*` tag push (or manually with `tag`
  and optional `packages`, default `none`):
  1. `verify` checks out the tag, waits for green CI on the exact tagged commit
     for tag pushes (manual dispatch runs the local fmt/clippy/docs/shellcheck
     checks instead) and runs the version check, Rust tests, `go vet` and
     `go test`; `build` depends on it.
  2. Builds amd64/arm64 static musl binaries and verifies neither ELF has an `INTERP` segment (static or static-pie).
  3. Creates the bundle tarballs, `.deb`/`.rpm` via `nfpm`, and smoke-tests the packages in Debian and Fedora containers.
  4. Attests build provenance for `dist/*`.
  5. Verifies provenance before uploading, uploads assets to the existing
     releases (drafts replaceable, published assets never overwritten),
     publishes `core-v*` with `--latest=false` and `v*` last, marking `v*`
     Latest only when it is the newest bundle.
  6. Runs the `publish-packages` matrix (`aur`, `aur-bin`, `ppa`; filtered by
     `packages` on manual dispatch). Each row downloads the published release
     archives, verifies checksums/attestations, then calls
     `./scripts/package.sh <target> --tag "$TAG" --publish --artifacts ...`;
     the target computes `pkgrel`, regenerates `PKGBUILD`/`.SRCINFO` or the
     Debian source package, and pushes to AUR or uploads to Launchpad.
  7. Runs the real `install.sh` in Debian, Ubuntu, Fedora and Arch containers.
  8. Runs `scripts/check-published-channels.sh` to verify release assets,
     checksums, Latest and the selected AUR repositories.
* **`pr-labels.yml`**: Derives one release label (`bug`, `enhancement`,
  `documentation`, `dependencies`, `internal`) from the Conventional Commit
  title/paths when no release label is present, and the required `PR / labels`
  check fails PRs that have none (`ignore-for-release` is also accepted). The
  labels drive `.github/release.yml` categories for generated release notes.
* **`core-sync.yml`**: Mirrors `core/core` into `kvunoff/whoisthat-core` on
  `core/core/**` changes and `core-v*` tags.
* **`deploy-docs.yml`**: Builds and deploys this VitePress documentation to GitHub Pages whenever changes are committed to `docs/**`.

## See also

- [Build & Run](/developers/build)
- [Testing](/developers/testing)
- [Documentation Guide](/developers/documentation)
