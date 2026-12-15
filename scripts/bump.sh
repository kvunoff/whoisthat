#!/usr/bin/env bash
#
# bump.sh — one-shot release driver for WhoisThat.
#
# It encodes the release policy from .local/UPDATE.md as a single validated
# command: bump versions, commit, tag, push and update GitHub releases.
# Version mirrors are written by scripts/check-versions.sh, which also verifies
# itself after every write, so this script never edits version files directly.
#
# Texts the agent/human fills before running:
#   .local/bump/commit.md    first line = commit summary, rest = body
#   .local/bump/release.md   release notes (bullets/prose)
# After a successful run with --push the texts move to *.md.backup and the
# working files are reset to an empty template.
#
# Kinds (see UPDATE.md):
#   tui          TUI-only release: bump TUI, new v* tag
#   core         core fix: bump core and the TUI patch, new core-v* + v*
#   core-bundle  core + TUI: bump both, new core-v* + v*
#   protocol     breaking IPC: core-bundle + protocol.txt/protocol.rs
#   packaging    packaging-only: bump the TUI patch, new v* tag
#
# Published release assets are immutable: every kind creates new tags and the
# script never moves or force-pushes an existing one.
#
# Usage:
#   ./scripts/bump.sh --kind tui --bump-type 2
#   ./scripts/bump.sh --kind core --bump-type 3
#   ./scripts/bump.sh --kind core-bundle --bump-type 3 [--tui-bump-type 3]
#   ./scripts/bump.sh --kind protocol --bump-type 3 --protocol 4
#   ./scripts/bump.sh --kind packaging --bump-type 3
#   ./scripts/bump.sh --kind tui --bump-type 2 --dry-run
#
# Flags:
#   --bump-type 1|major  2|minor  3|patch  4|pkgrel
#   --protocol N         new IPC epoch (kind protocol only)
#   --dry-run            print the plan and diffs, write nothing
#   --fast               skip fmt/clippy/tests (check-versions always runs)
#   --push               push main/tags and create draft GitHub releases
#   --no-release         with --push: push main only, keep release tags local
#   --allow-source       allow kind packaging with src/** or core/core/** changes
#   --allow-untracked    allow committing untracked files (default: refuse)
#   --branch NAME        branch to release from (default: main)
#
# Without --push everything stays local and the .md files are kept, so the
# printed commands can be run by hand.

set -uo pipefail

export LC_ALL=C

ROOT=$(cd "$(dirname "$0")/.." && pwd) || exit 1
cd "$ROOT" || exit 1

BUMP_DIR=".local/bump"
COMMIT_FILE="$BUMP_DIR/commit.md"
RELEASE_FILE="$BUMP_DIR/release.md"
SENTINEL="bump: fill in"

KIND=""
LEVEL=""
TUI_LEVEL=""
PROTOCOL_NEW=""
DRY=0
FAST=0
PUSH=0
NO_RELEASE=0
ALLOW_SOURCE=0
ALLOW_UNTRACKED=0
SKELETON=0
BRANCH=main

SNAPS=()

die()  { printf 'bump: %s\n' "$*" >&2; exit 1; }
warn() { printf 'bump: warning: %s\n' "$*" >&2; }
info() { printf 'bump: %s\n' "$*"; }
step() { printf '\n== %s ==\n' "$*"; }

usage() {
    cat <<'EOF'
Release driver for WhoisThat.

Usage:
  ./scripts/bump.sh --kind tui --bump-type 2
  ./scripts/bump.sh --kind core --bump-type 3
  ./scripts/bump.sh --kind core-bundle --bump-type 3 [--tui-bump-type 3]
  ./scripts/bump.sh --kind protocol --bump-type 3 --protocol 4
  ./scripts/bump.sh --kind packaging --bump-type 3

Kinds: tui, core, core-bundle, protocol, packaging.
Bump types: 1/major, 2/minor, 3/patch, 4/pkgrel (accepted for packaging).

Options:
  --bump-type TYPE       major|minor|patch|pkgrel (or 1..4)
  --tui-bump-type TYPE   TUI level for core-bundle/protocol (default: --bump-type)
  --protocol N           new IPC epoch (kind protocol only)
  --dry-run              print the plan and diffs, write nothing
  --fast                 skip fmt/clippy/tests
  --push                 push main/tags and create draft GitHub releases
  --no-release           with --push: push main only, keep release tags local
  --allow-source         allow kind packaging with src/** or core/core/** changes
  --allow-untracked      allow committing untracked files (default: refuse)
  --branch NAME          branch to release from (default: main)
  --skeleton             generate a draft release.md from <last tag>..HEAD subjects
                         (only when release.md is still the template; never publishes)
  -h, --help             show this help

Texts are read from .local/bump/commit.md and .local/bump/release.md.
EOF
}

tag_exists_local()  { git rev-parse --verify --quiet "refs/tags/$1" >/dev/null; }
tag_exists_remote() { [ -n "$(git ls-remote --tags --refs origin "refs/tags/$1" 2>/dev/null)" ]; }

semver_ok() { printf '%s' "$1" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; }
uint_ok()   { printf '%s' "$1" | grep -Eq '^[0-9]+$'; }

bump_semver() {
    local v=$1 level=$2 major minor patch
    IFS=. read -r major minor patch <<< "$v"
    case "$level" in
        major) printf '%s.0.0\n' "$((major + 1))" ;;
        minor) printf '%s.%s.0\n' "$major" "$((minor + 1))" ;;
        patch) printf '%s.%s.%s\n' "$major" "$minor" "$((patch + 1))" ;;
        *)     return 1 ;;
    esac
}

normalize_level() {
    case "$1" in
        1|major) echo major ;;
        2|minor) echo minor ;;
        3|patch) echo patch ;;
        4|pkgrel) echo pkgrel ;;
        *) return 1 ;;
    esac
}

# --- arguments ---------------------------------------------------------------

while [ $# -gt 0 ]; do
    case "$1" in
        --kind)          KIND="${2:-}"; shift 2 ;;
        --bump-type)     LEVEL="$(normalize_level "${2:-}")" || die "bad --bump-type: ${2:-}"; shift 2 ;;
        --tui-bump-type) TUI_LEVEL="$(normalize_level "${2:-}")" || die "bad --tui-bump-type: ${2:-}"; shift 2 ;;
        --protocol)      PROTOCOL_NEW="${2:-}"; shift 2 ;;
        --branch)        BRANCH="${2:-}"; shift 2 ;;
        --skeleton)      SKELETON=1; shift ;;
        --dry-run)       DRY=1; shift ;;
        --fast)          FAST=1; shift ;;
        --push)          PUSH=1; shift ;;
        --no-release)    NO_RELEASE=1; shift ;;
        --allow-source)  ALLOW_SOURCE=1; shift ;;
        --allow-untracked) ALLOW_UNTRACKED=1; shift ;;
        -h|--help)       usage; exit 0 ;;
        *)               die "unknown argument: $1" ;;
    esac
done

if [ -z "$LEVEL" ] && [ "$KIND" = packaging ]; then
    LEVEL="patch"
fi
[ -n "$LEVEL" ] || die "--bump-type is required"

case "$KIND" in
    tui|core|core-bundle|protocol|packaging) ;;
    "") die "--kind is required (tui, core, core-bundle, protocol, packaging)" ;;
    *)  die "unknown --kind: $KIND" ;;
esac

# pkgrel is no longer a release level: assets live on immutable tags, so a
# packaging-only change ships as a new patch bundle.
if [ "$LEVEL" = pkgrel ]; then
    [ "$KIND" = packaging ] || die "--bump-type pkgrel only works with --kind packaging"
    LEVEL="patch"
fi

if [ "$KIND" = packaging ] && [ "$LEVEL" != patch ]; then
    die "--kind packaging only supports --bump-type 3, patch or pkgrel"
fi
if [ -n "$TUI_LEVEL" ] && [ "$KIND" != core-bundle ] && [ "$KIND" != protocol ]; then
    die "--tui-bump-type only works with --kind core-bundle or protocol"
fi

if [ "$KIND" = protocol ]; then
    [ -n "$PROTOCOL_NEW" ] || die "--kind protocol needs --protocol N"
else
    [ -z "$PROTOCOL_NEW" ] || die "--protocol is only valid with --kind protocol"
fi

case "$KIND" in
    core-bundle|protocol) TUI_LEVEL=${TUI_LEVEL:-$LEVEL} ;;
esac
if [ -n "$TUI_LEVEL" ]; then
    case "$TUI_LEVEL" in
        major|minor|patch) ;;
        *) die "--tui-bump-type must be major, minor or patch" ;;
    esac
fi

# --- current versions --------------------------------------------------------

tui_old=$(sed -n 's/^version = "\([^"]*\)"$/\1/p' Cargo.toml | head -n1)
core_old=$(sed -n 's/^const CoreVersion = "\([^"]*\)"$/\1/p' core/core/lib/version/version.go | head -n1)
protocol_old=$(tr -d '[:space:]' < core/core/lib/version/protocol.txt)
pkgrel_old=$(sed -n 's/^pkgrel=//p' pkg/aur/PKGBUILD)

for pair in "Cargo.toml:$tui_old" "CoreVersion:$core_old" "protocol.txt:$protocol_old" "pkgrel:$pkgrel_old"; do
    [ -n "${pair#*:}" ] || die "cannot read ${pair%%:*} from the tree"
done
semver_ok "$tui_old" || die "Cargo.toml version is not X.Y.Z"
semver_ok "$core_old" || die "CoreVersion is not X.Y.Z"
uint_ok "$protocol_old" || die "protocol.txt is not an integer"
uint_ok "$pkgrel_old" || die "PKGBUILD pkgrel is not an integer"

# --- target versions ---------------------------------------------------------

tui_new=$tui_old
core_new=$core_old
protocol_new=$protocol_old
pkgrel_new=$pkgrel_old

case "$KIND" in
    tui)
        tui_new=$(bump_semver "$tui_old" "$LEVEL") || die "cannot bump TUI"
        pkgrel_new=1
        ;;
    core)
        core_new=$(bump_semver "$core_old" "$LEVEL") || die "cannot bump core"
        tui_new=$(bump_semver "$tui_old" patch) || die "cannot bump TUI"
        pkgrel_new=1
        ;;
    core-bundle)
        core_new=$(bump_semver "$core_old" "$LEVEL") || die "cannot bump core"
        tui_new=$(bump_semver "$tui_old" "$TUI_LEVEL") || die "cannot bump TUI"
        pkgrel_new=1
        ;;
    protocol)
        core_new=$(bump_semver "$core_old" "$LEVEL") || die "cannot bump core"
        tui_new=$(bump_semver "$tui_old" "$TUI_LEVEL") || die "cannot bump TUI"
        pkgrel_new=1
        printf '%s' "$PROTOCOL_NEW" | grep -Eq '^[1-9][0-9]*$' ||
            die "--protocol must be a positive integer without leading zeros"
        [ "$PROTOCOL_NEW" -gt "$protocol_old" ] || die "--protocol must be > $protocol_old"
        protocol_new=$PROTOCOL_NEW
        ;;
    packaging)
        tui_new=$(bump_semver "$tui_old" patch) || die "cannot bump TUI"
        pkgrel_new=1
        ;;
esac

v_new="v$tui_new"
core_new_tag="core-v$core_new"
v_old_tag="v$tui_old"

# --- preflight ---------------------------------------------------------------

[ "$(git rev-parse --is-inside-work-tree 2>/dev/null)" = "true" ] || die "not a git repository"
[ "$(git rev-parse --abbrev-ref HEAD)" = "$BRANCH" ] || die "must run on branch $BRANCH (now: $(git rev-parse --abbrev-ref HEAD))"

for marker in MERGE_HEAD REBASE_HEAD CHERRY_PICK_HEAD rebase-merge rebase-apply; do
    [ -e "$(git rev-parse --git-dir)/$marker" ] && die "git operation in progress ($marker); finish it first"
done

git diff --cached --quiet || die "there are staged changes; commit or unstage them first"

untracked=$(git status --porcelain | sed -n 's/^?? //p')
if [ -n "$untracked" ] && [ "$ALLOW_UNTRACKED" -eq 0 ]; then
    die "untracked files present; commit/remove them or pass --allow-untracked: $(printf '%s\n' "$untracked" | head -n3 | tr '\n' ' ')"
fi

./scripts/check-versions.sh || die "tree is already inconsistent; fix it first"

# Include both uncommitted changes and commits since the last release tag:
# a clean working tree can still carry committed source changes.
tag_exists_local "$v_old_tag" || warn "tag $v_old_tag not found; checking working tree changes only"
changed_paths_since() {
    local base=$1
    {
        if tag_exists_local "$base"; then
            git diff --name-only "$base"..HEAD 2>/dev/null || true
        fi
        git status --porcelain | sed -e 's/^...//' -e 's/.* -> //'
    } | sed '/^$/d' | sort -u
}

if [ "$KIND" = packaging ] && [ "$ALLOW_SOURCE" -eq 0 ]; then
    source_changes=$(changed_paths_since "$v_old_tag" | grep -E '^(src/|core/core/)' || true)
    [ -z "$source_changes" ] || die "--kind packaging only touches packaging; source changed: $(echo "$source_changes" | head -n3 | tr '\n' ' ')(use --allow-source to override)"
fi

if [ "$KIND" = core ]; then
    tui_changes=$(changed_paths_since "$v_old_tag" | grep -E '^src/' || true)
    [ -z "$tui_changes" ] || warn "TUI sources changed; did you mean --kind core-bundle? They will ship in this bundle"
fi

if [ "$KIND" = tui ]; then
    core_changes=$(changed_paths_since "$v_old_tag" | grep -E '^core/core/' || true)
    [ -z "$core_changes" ] || warn "core sources changed; did you mean --kind core-bundle? CoreVersion will not bump and no core-v* tag will be created"
fi

new_tags=()
case "$KIND" in
    tui|packaging)        new_tags+=("$v_new") ;;
    core|core-bundle|protocol) new_tags+=("$core_new_tag" "$v_new") ;;
esac

if [ "${#new_tags[@]}" -gt 0 ]; then
    for tag in "${new_tags[@]}"; do
        tag_exists_local "$tag" && die "tag $tag already exists locally"
        if [ "$PUSH" -eq 1 ] && tag_exists_remote "$tag"; then
            die "tag $tag already exists on origin"
        fi
    done
fi

if [ "$PUSH" -eq 1 ] && [ "$NO_RELEASE" -eq 0 ]; then
    gh auth status >/dev/null 2>&1 || die "gh is not authenticated; run gh auth login or pass --no-release"
    for tag in "${new_tags[@]}"; do
        if gh release view "$tag" >/dev/null 2>&1; then
            die "GitHub release $tag already exists"
        fi
    done
    stale_drafts=$(gh release list --limit 20 --json tagName,isDraft -q '.[] | select(.isDraft) | .tagName' 2>/dev/null || true)
    if [ -n "$stale_drafts" ]; then
        warn "existing draft releases (check for a failed release.yml): $(printf '%s' "$stale_drafts" | tr '\n' ' ')"
    fi
fi

# --- texts -------------------------------------------------------------------

write_commit_template() {
    mkdir -p "$BUMP_DIR"
    printf '<!-- %s: first non-empty line = commit summary, rest = body -->\n' "$SENTINEL" > "$COMMIT_FILE"
}

write_release_template() {
    mkdir -p "$BUMP_DIR"
    printf '<!-- %s: release notes (bullets or prose) -->\n' "$SENTINEL" > "$RELEASE_FILE"
}

release_skeleton_text() {
    local range=""
    if tag_exists_local "$v_old_tag"; then
        range="${v_old_tag}..HEAD"
    fi
    printf '<!-- skeleton from %s: edit into user-facing notes, then remove this comment -->\n' "${range:-last 20 commits}"
    if [ -n "$range" ]; then
        git log --format='- %s' "$range"
    else
        git log -20 --format='- %s'
    fi
}

write_release_skeleton() {
    mkdir -p "$BUMP_DIR"
    local range=""
    if tag_exists_local "$v_old_tag"; then
        range="${v_old_tag}..HEAD"
    fi
    release_skeleton_text > "$RELEASE_FILE"
    warn "--skeleton: drafted $RELEASE_FILE from ${range:-HEAD~20..HEAD}; edit it before releasing"
}

if [ "$SKELETON" -eq 1 ]; then
    if [ ! -f "$RELEASE_FILE" ] || grep -q "$SENTINEL" "$RELEASE_FILE"; then
        if [ "$DRY" -eq 1 ]; then
            release_skeleton_text
        else
            write_release_skeleton
        fi
    else
        warn "--skeleton: $RELEASE_FILE already filled in, leaving it untouched"
    fi
    exit 0
fi

if [ ! -f "$COMMIT_FILE" ]; then
    [ "$DRY" -eq 1 ] && die "$COMMIT_FILE is missing (dry-run writes nothing)"
    write_commit_template
    die "created $COMMIT_FILE; fill it in and rerun"
fi
if [ ! -f "$RELEASE_FILE" ]; then
    [ "$DRY" -eq 1 ] && die "$RELEASE_FILE is missing (dry-run writes nothing)"
    write_release_template
    die "created $RELEASE_FILE; fill it in and rerun"
fi

grep -q "$SENTINEL" "$COMMIT_FILE"  && die "$COMMIT_FILE is still the template"
grep -q "$SENTINEL" "$RELEASE_FILE" && die "$RELEASE_FILE is still the template"

summary=$(awk 'NF { print; exit }' "$COMMIT_FILE")
[ -n "$summary" ] || die "$COMMIT_FILE is empty"
if printf '%s' "$summary" | grep -Eq '^(v|core-v)[0-9]+\.[0-9]+\.[0-9]+'; then
    die "commit.md must not start with a tag; the script adds it"
fi

first_line=$(awk 'NF { print NR; exit }' "$COMMIT_FILE")
commit_body=$(tail -n +$((first_line + 1)) "$COMMIT_FILE" | sed -e '/./,$!d')
release_text=$(sed -e '/./,$!d' "$RELEASE_FILE")
[ -n "$release_text" ] || die "$RELEASE_FILE is empty"
if printf '%s\n' "$release_text" | grep -qi 'Full Changelog'; then
    die "$RELEASE_FILE must not contain a Full Changelog line; the script adds it"
fi
if printf '%s\n' "$release_text" | grep -qi '^### What'; then
    die "$RELEASE_FILE must not contain a What's Changed header; the script adds it"
fi

# --- changelog base ----------------------------------------------------------

oldest_tag() {
    git tag --list "$1" --sort=version:refname | head -n1
}

resolve_base() {
    local prefix=$1 level=$2 old=$3
    local major minor patch candidate="" pattern=""
    IFS=. read -r major minor patch <<< "$old"
    case "$level" in
        patch)
            candidate="${prefix}${old}"
            ;;
        minor)
            candidate="${prefix}${major}.${minor}.0"
            pattern="${prefix}${major}.${minor}.*"
            ;;
        major)
            candidate="${prefix}${major}.0.0"
            pattern="${prefix}${major}.*"
            ;;
    esac

    if [ -n "$candidate" ] && tag_exists_local "$candidate"; then
        printf '%s\n' "$candidate"
        return 0
    fi
    if [ -n "$pattern" ]; then
        candidate=$(git tag --list "$pattern" --sort=version:refname | head -n1)
        if [ -n "$candidate" ]; then
            warn "changelog base $candidate (the exact $level base does not exist)"
            printf '%s\n' "$candidate"
            return 0
        fi
    fi
    if [ "$level" = major ] || [ "$level" = minor ]; then
        candidate=$(oldest_tag "${prefix}*")
        if [ -n "$candidate" ]; then
            warn "using the oldest tag $candidate as changelog base"
            printf '%s\n' "$candidate"
            return 0
        fi
    fi
    return 1
}

bundle_base=""
core_base=""

case "$KIND" in
    tui)
        bundle_base=$(resolve_base "v" "$LEVEL" "$tui_old") || die "cannot resolve the changelog base for $v_old_tag"
        ;;
    core|packaging)
        bundle_base=$(resolve_base "v" patch "$tui_old") || die "cannot resolve the changelog base for $v_old_tag"
        ;;
    core-bundle|protocol)
        bundle_base=$(resolve_base "v" "$TUI_LEVEL" "$tui_old") || die "cannot resolve the changelog base for $v_old_tag"
        ;;
esac

case "$KIND" in
    core|core-bundle|protocol)
        if [ -z "$(git tag --list 'core-v*' | head -n1)" ]; then
            core_base="$v_old_tag"
            tag_exists_local "$core_base" || die "cannot resolve the first core changelog base ($core_base)"
        else
            core_base=$(resolve_base "core-v" "$LEVEL" "$core_old") || die "cannot resolve the changelog base for core-v$core_old"
        fi
        ;;
esac

# --- plan output -------------------------------------------------------------

info "kind:        $KIND"
info "bump:        $LEVEL${TUI_LEVEL:+ (tui: $TUI_LEVEL)}"
info "TUI:         $tui_old -> $tui_new"
info "core:        $core_old -> $core_new"
info "protocol:    $protocol_old -> $protocol_new"
info "pkgrel:      $pkgrel_old -> $pkgrel_new"
info "summary:     $summary"
[ -n "$bundle_base" ] && info "bundle base: $bundle_base"
[ -n "$core_base" ] && info "core base:   $core_base"

step "working tree (everything below is committed by git add -A)"
git status --short | head -n 50
status_count=$(git status --porcelain | wc -l | tr -d ' ')
[ "$status_count" -le 50 ] || info "  ... ($status_count changed entries total)"

minor_range_hint() {
    local base=$1 label=$2
    local range_file="$BUMP_DIR/range-${label}.txt" count log_text
    step "minor release: $label notes must cover every change since $base"
    log_text=$(git log --format='  %h %s' "$base..HEAD" 2>/dev/null || true)
    count=$(printf '%s\n' "$log_text" | sed '/^$/d' | wc -l | tr -d ' ')
    if [ "$DRY" -eq 1 ]; then
        printf 'Full committed range (%s commits; not written in dry-run); preview:\n' "$count"
        printf '%s\n' "$log_text" | head -n 40
    else
        printf '%s\n' "$log_text" > "$range_file"
        printf 'Full committed range written to %s (%s commits); preview:\n' "$range_file" "$count"
        head -n 40 "$range_file"
    fi
    printf 'Working tree vs %s:\n' "$base"
    git diff --stat "$base" 2>/dev/null | tail -n 20
}

bundle_minor=0
case "$KIND" in
    tui)                  [ "$LEVEL" = minor ] && bundle_minor=1 ;;
    core-bundle|protocol) [ "$TUI_LEVEL" = minor ] && bundle_minor=1 ;;
esac

if [ "$bundle_minor" -eq 1 ] && [ -n "$bundle_base" ]; then
    minor_range_hint "$bundle_base" "bundle"
fi
if [ -n "$core_base" ] && [ "$LEVEL" = minor ]; then
    info "core notes are generated over $core_base..$core_new_tag and already cover the whole minor cycle"
fi

if [ "$DRY" -eq 1 ]; then
    step "version diff (nothing is written)"
    ./scripts/check-versions.sh --set "tui=$tui_new" "core=$core_new" "protocol=$protocol_new" "pkgrel=$pkgrel_new" --dry-run || die "dry-run failed"

    step "plan"
    echo "  commit   $v_new: $summary"
    echo "  tag      $v_new (new)"
    case "$KIND" in
        core|core-bundle|protocol)
            echo "  tag      $core_new_tag (new, same commit)"
            echo "  release  create draft $core_new_tag and $v_new"
            ;;
        *)
            echo "  release  create draft $v_new"
            ;;
    esac
    exit 0
fi

# --- pre-release checks ------------------------------------------------------

if [ "$FAST" -eq 0 ]; then
    step "pre-release checks"
    ./scripts/check-docs.sh              || die "check-docs failed"
    ./scripts/check-swallowed-errors.sh  || die "swallowed-errors check failed"
    cargo fmt --all --check              || die "cargo fmt failed"
    cargo clippy --all-targets --no-deps --locked -- -D warnings || die "cargo clippy failed"
    cargo test --locked                  || die "cargo test failed"
    gofmt_out=$(gofmt -l core/core)
    [ -z "$gofmt_out" ] || die "gofmt needed: $gofmt_out"
    ( cd core/core && \
        go vet ./... && \
        go build ./... && \
        go mod tidy -diff && \
        if command -v gcc >/dev/null 2>&1 && [ "$(go env CGO_ENABLED)" = 1 ]; then
            go test -race -shuffle=on ./...
        else
            go test -shuffle=on ./...
        fi ) || die "go checks failed"
    if command -v shellcheck >/dev/null 2>&1; then
        ./scripts/lint-shell.sh || die "shellcheck failed"
    else
        warn "shellcheck not found; skipping lint-shell (CI will run it)"
    fi
    git diff --check                     || die "whitespace errors (git diff --check)"
else
    step "checks skipped (--fast)"
fi

# --- apply versions ----------------------------------------------------------

snapshot_files_from_dryrun() {
    local dry=$1 snap=$2 f
    while IFS= read -r f; do
        [ -n "$f" ] || continue
        mkdir -p "$snap/$(dirname "$f")"
        cp -p "$f" "$snap/$f"
    done < <(sed -n 's/^  would update //p' "$dry")
    # makepkg --printsrcinfo may rewrite more than the version fields, so keep
    # the pre-bump metadata even if the dry-run diff did not list a change.
    if [ -f pkg/aur/.SRCINFO ]; then
        mkdir -p "$snap/pkg/aur"
        cp -p pkg/aur/.SRCINFO "$snap/pkg/aur/.SRCINFO"
    fi
}

restore_snapshot() {
    local snap=$1 f
    while IFS= read -r -d '' f; do
        [ -f "$snap/$f" ] || continue
        cp -p "$snap/$f" "$f"
    done < <(cd "$snap" && find . -type f -print0)
}

rollback_all() {
    local i
    for ((i = ${#SNAPS[@]} - 1; i >= 0; i--)); do
        restore_snapshot "${SNAPS[i]}"
        rm -rf "${SNAPS[i]}"
    done
    SNAPS=()
}

abort_bump() {
    rollback_all
    die "$* (version files restored)"
}

apply_versions() {
    local t=$1 c=$2 p=$3 r=$4 dry snap
    dry=$(mktemp) || die "mktemp failed"
    if ! ./scripts/check-versions.sh --set "tui=$t" "core=$c" "protocol=$p" "pkgrel=$r" --dry-run > "$dry" 2>&1; then
        cat "$dry" >&2
        rm -f "$dry"
        abort_bump "version dry-run failed"
    fi
    snap=$(mktemp -d) || die "mktemp failed"
    snapshot_files_from_dryrun "$dry" "$snap"
    if ! ./scripts/check-versions.sh --set "tui=$t" "core=$c" "protocol=$p" "pkgrel=$r"; then
        restore_snapshot "$snap"
        rm -rf "$snap" "$dry"
        abort_bump "version update failed"
    fi
    SNAPS+=("$snap")
    rm -f "$dry"
}

step "applying versions"
apply_versions "$tui_new" "$core_new" "$protocol_new" "$pkgrel_new"

# Regenerate AUR metadata when the tool exists; check-versions already kept
# pkgver/pkgrel/source in sync, but a manual PKGBUILD edit (deps) needs this.
if command -v makepkg >/dev/null 2>&1; then
    ( cd pkg/aur && makepkg --printsrcinfo > .SRCINFO ) || abort_bump "makepkg --printsrcinfo failed"
else
    warn "makepkg not found; .SRCINFO was updated for version fields only"
fi

step "post-bump checks"
./scripts/check-versions.sh || abort_bump "version check failed after the bump"
if [ "$FAST" -eq 0 ]; then
    cargo test --quiet protocol_version_matches_shared_file || abort_bump "protocol mirror test failed"
    ( cd core/core && go build ./... ) || abort_bump "go build failed"
fi

# --- commit and tag ----------------------------------------------------------

commit_now() {
    local label=$1
    if [ -n "$commit_body" ]; then
        git commit -m "$label: $summary" -m "$commit_body" || return 1
    else
        git commit -m "$label: $summary" || return 1
    fi
}

commit_all() {
    local label=$1
    git add -A || abort_bump "git add failed"
    [ -n "$(git diff --cached --name-only)" ] || abort_bump "nothing to commit for $label"
    if ! commit_now "$label"; then
        # Preflight guarantees a clean index; restore the index and version
        # files so the user's feature changes stay in the working tree.
        git reset -q >/dev/null 2>&1 || true
        rollback_all
        die "commit failed (version files restored, index reset; working tree changes kept)"
    fi
}

tag_new() {
    git tag -a "$1" -m "$1: $summary" ||
        die "cannot create tag $1; commit $(git rev-parse --short HEAD 2>/dev/null || echo HEAD) exists, inspect git state and finish tags manually"
}

step "committing"
commit_all "$v_new"
# The commit exists now; snapshots are no longer used for rollback.
for snap in "${SNAPS[@]}"; do rm -rf "$snap"; done
SNAPS=()
case "$KIND" in
    core|core-bundle|protocol) tag_new "$core_new_tag" ;;
esac
tag_new "$v_new"

# --- publish -----------------------------------------------------------------

run_push() {
    [ "$PUSH" -eq 1 ] || return 0

    step "pushing"
    git push origin "$BRANCH" || die "git push $BRANCH failed"
    if [ "$NO_RELEASE" -eq 1 ]; then
        info "release tags kept local (--no-release); push them to publish"
        return 0
    fi
    for tag in "${new_tags[@]}"; do
        git push origin "$tag" || die "push $tag failed"
    done
}

notes_file() {
    local out=$1
    shift
    {
        printf '### What'\''s Changed\n\n'
        printf '%s\n\n' "$release_text"
        printf '**Full Changelog**: https://github.com/kvunoff/whoisthat/compare/%s...%s\n' "$1" "$2"
    } > "$out"
}

run_releases() {
    [ "$PUSH" -eq 1 ] || return 0
    [ "$NO_RELEASE" -eq 0 ] || { info "releases skipped (--no-release)"; return 0; }

    step "GitHub draft releases"
    local tmp
    tmp=$(mktemp) || die "mktemp failed"

    # Drafts stay invisible to /releases/latest until the release workflow has
    # uploaded every asset and published them.
    case "$KIND" in
        core|core-bundle|protocol)
            local core_args=(--title "$core_new_tag: $summary" --generate-notes --draft)
            [ -n "$core_base" ] && core_args+=(--notes-start-tag "$core_base")
            gh release create "$core_new_tag" "${core_args[@]}" \
                || die "gh release create $core_new_tag failed"
            ;;
    esac

    notes_file "$tmp" "$bundle_base" "$v_new"
    gh release create "$v_new" \
        --title "$v_new: $summary" \
        --notes-file "$tmp" \
        --draft \
        || die "gh release create $v_new failed"
    rm -f "$tmp"
}

run_push
run_releases

# --- rotate texts ------------------------------------------------------------

if [ "$PUSH" -eq 1 ] && [ "$NO_RELEASE" -eq 0 ]; then
    mv "$COMMIT_FILE" "$COMMIT_FILE.backup" || die "cannot back up $COMMIT_FILE"
    mv "$RELEASE_FILE" "$RELEASE_FILE.backup" || die "cannot back up $RELEASE_FILE"
    write_commit_template
    write_release_template
    info "texts moved to *.md.backup; working files reset"
elif [ "$PUSH" -eq 1 ]; then
    info "texts kept (--no-release)"
else
    info "texts kept; run git push / gh release manually when ready"
fi

step "done"
info "TUI $tui_old -> $tui_new"
info "core $core_old -> $core_new"
info "protocol $protocol_old -> $protocol_new"
info "pkgrel $pkgrel_old -> $pkgrel_new"
printf '\nVerify after publishing:\n'
printf '  gh release list --limit 4\n'
printf '  gh run list --workflow Release --limit 3\n'
printf '  git ls-remote --tags --sort=-version:refname origin "refs/tags/v*" | head -3\n'
