#!/usr/bin/env bash
# Verify that a published release and its selected channels are consistent.
#
# Used by release.yml after publish/packaging jobs. Works the same for a fresh
# tag push and for a manual dispatch/backfill of an older tag: Latest must be
# the newest published v* release (not necessarily TAG), and AUR is checked
# only for the repositories that were actually updated by this run.
set -uo pipefail

die() { printf 'check-published: %s\n' "$*" >&2; exit 1; }
log() { printf 'check-published: %s\n' "$*"; }

REPO="${GITHUB_REPOSITORY:-${GH_REPO:-}}"
[ -n "$REPO" ] || die "GITHUB_REPOSITORY/GH_REPO is required"

TAG="${TAG:-}"
printf '%s' "$TAG" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' ||
    die "TAG must look like vX.Y.Z (got '$TAG')"
VERSION=${TAG#v}

CORE_TAG="${CORE_TAG:-}"
if [ -n "$CORE_TAG" ]; then
    printf '%s' "$CORE_TAG" | grep -Eq '^core-v[0-9]+\.[0-9]+\.[0-9]+$' ||
        die "CORE_TAG must look like core-vX.Y.Z (got '$CORE_TAG')"
fi

PKGREL="${PKGREL:-$(sed -n 's/^pkgrel=//p' pkg/aur/PKGBUILD 2>/dev/null | head -n1)}"
printf '%s' "$PKGREL" | grep -Eq '^[0-9]+$' || die "cannot read pkgrel"

AUR_CHANNELS="${AUR_CHANNELS-aur,aur-bin}"

TMP=$(mktemp -d) || die "mktemp failed"
trap 'rm -rf "$TMP"' EXIT

gh_release_view() {
    gh release view "$1" --repo "$REPO" "${@:2}"
}

check_assets() {
    local tag=$1 dir=$2 expected=$3 actual missing extra
    local draft
    draft=$(gh_release_view "$tag" --json isDraft -q .isDraft) ||
        die "cannot read release $tag"
    [ "$draft" = "false" ] || die "release $tag is still a draft"

    actual=$(gh_release_view "$tag" --json assets -q '.assets[].name' | sort) ||
        die "cannot read assets for $tag"
    expected=$(printf '%s\n' "$expected" | sort)
    if [ "$actual" != "$expected" ]; then
        missing=$(comm -23 <(printf '%s\n' "$expected") <(printf '%s\n' "$actual"))
        extra=$(comm -13 <(printf '%s\n' "$expected") <(printf '%s\n' "$actual"))
        [ -z "$missing" ] || printf 'missing assets for %s:\n%s\n' "$tag" "$missing" >&2
        [ -z "$extra" ] || printf 'unexpected assets for %s:\n%s\n' "$tag" "$extra" >&2
        die "release $tag asset set mismatch"
    fi

    mkdir -p "$dir" || die "cannot create $dir"
    gh release download "$tag" --repo "$REPO" --dir "$dir" >/dev/null ||
        die "cannot download assets for $tag"
    [ -f "$dir/SHA256SUMS" ] || die "release $tag has no SHA256SUMS"
    ( cd "$dir" && sha256sum -c SHA256SUMS >/dev/null ) ||
        die "SHA256SUMS verification failed for $tag"
    log "release $tag assets and checksums ok"
}

check_bundle() {
    local expected
    expected=$(cat <<EOF
SHA256SUMS
whoisthat-${VERSION}-${PKGREL}.aarch64.rpm
whoisthat-${VERSION}-${PKGREL}.x86_64.rpm
whoisthat-linux-amd64.tar.gz
whoisthat-linux-arm64.tar.gz
whoisthat_${VERSION}-${PKGREL}_amd64.deb
whoisthat_${VERSION}-${PKGREL}_arm64.deb
EOF
)
    check_assets "$TAG" "$TMP/bundle" "$expected"
}

check_core() {
    local expected
    expected=$(cat <<EOF
SHA256SUMS
whoisthat-core-linux-amd64.tar.gz
whoisthat-core-linux-arm64.tar.gz
EOF
)
    check_assets "$CORE_TAG" "$TMP/core" "$expected"
}

check_latest() {
    local latest newest
    latest=$(gh api "repos/${REPO}/releases/latest" --jq .tag_name) ||
        die "cannot read GitHub Latest release"
    newest=$(gh release list --repo "$REPO" --exclude-drafts --limit 100 \
        --json tagName,isPrerelease \
        -q '.[] | select(.isPrerelease == false) | .tagName' |
        grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' |
        sort -V | tail -n1)
    [ -n "$newest" ] || die "no published v* release found"
    [ "$latest" = "$newest" ] ||
        die "GitHub Latest is '${latest}', expected newest v* release '${newest}'"
    log "GitHub Latest is $latest"
}

check_aur() {
    local repo=$1 dir="$TMP/aur-$1" attempt ver rel
    local attempts="${AUR_RETRIES:-5}" delay="${AUR_RETRY_DELAY:-10}"
    rm -rf "$dir"
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        rm -rf "$dir"
        if git clone -q --depth 1 "https://aur.archlinux.org/${repo}.git" "$dir" 2>/dev/null; then
            break
        fi
        [ "$attempt" -lt "$attempts" ] && sleep "$delay"
    done
    [ -f "$dir/PKGBUILD" ] || die "cannot clone live AUR repo $repo"
    ver=$(sed -n 's/^pkgver=//p' "$dir/PKGBUILD" | head -n1)
    rel=$(sed -n 's/^pkgrel=//p' "$dir/PKGBUILD" | head -n1)
    [ "$ver" = "$VERSION" ] ||
        die "$repo: live pkgver=$ver, expected $VERSION"
    printf '%s' "$rel" | grep -Eq '^[0-9]+$' ||
        die "$repo: invalid pkgrel='$rel'"
    log "$repo: pkgver=$ver pkgrel=$rel ok"
}

check_bundle
if [ -n "$CORE_TAG" ]; then
    check_core
else
    log "no core-v tag for this layout; skipping core release check"
fi
check_latest

if [ -n "$AUR_CHANNELS" ]; then
    IFS=',' read -r -a channels <<< "$AUR_CHANNELS"
    for repo in "${channels[@]}"; do
        repo=$(printf '%s' "$repo" | tr -d '[:space:]')
        [ -n "$repo" ] || continue
        case "$repo" in
            aur|aur-bin) check_aur "$repo" ;;
            *) die "unknown AUR channel: $repo" ;;
        esac
    done
fi

log "published channels verified for $TAG ($AUR_CHANNELS)"
