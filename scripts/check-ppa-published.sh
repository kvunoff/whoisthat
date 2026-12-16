#!/usr/bin/env bash
# Verify that the latest bundle release is present in the Ubuntu PPA.
# Async by design: runs on a schedule, never blocks a release. On failure
# it opens (or reports) a single `ppa-verify` issue when CREATE_ISSUE=1.
#
# Usage: scripts/check-ppa-published.sh [vX.Y.Z] [index-base-url]
# Defaults: newest v* tag by version sort; the real Launchpad index.
# Series list mirrors scripts/package/_common.sh (noble,resolute).
set -uo pipefail

TAG="${1:-}"
INDEX_BASE="${2:-https://ppa.launchpadcontent.net/kvunoff/whoisthat/ubuntu}"
SERIES_LIST="${PPA_SERIES:-noble resolute}"

if [ -z "$TAG" ]; then
    TAG=$(git ls-remote --tags --sort=-version:refname origin 'refs/tags/v*' 2>/dev/null |
        sed -n 's|.*/refs/tags/\(v[0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)$|\1|p' | head -n1)
fi
if ! printf '%s' "$TAG" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
    echo "check-ppa-published: cannot resolve a vX.Y.Z tag (got '$TAG')" >&2
    exit 1
fi
VERSION=${TAG#v}

missing=""
for series in $SERIES_LIST; do
    url="$INDEX_BASE/dists/$series/main/binary-amd64/Packages.gz"
    if curl -fsSL --max-time 30 "$url" 2>/dev/null | gzip -dc 2>/dev/null |
        grep -q "^Version: ${VERSION}-"; then
        echo "ppa-verify: $series has $VERSION"
    else
        echo "ppa-verify: $series does NOT have $VERSION" >&2
        missing="$missing $series"
    fi
done

if [ -z "$missing" ]; then
    exit 0
fi

if [ "${CREATE_ISSUE:-0}" = "1" ] && command -v gh >/dev/null 2>&1; then
    title="PPA verification failed for $TAG"
    body="The latest bundle release $TAG is missing from the PPA series:$missing

Index checked: $INDEX_BASE/dists/<series>/main/binary-amd64/Packages.gz
Re-run the Release workflow with deb-rev bumped for the affected series, or upload manually via scripts/package.sh ppa --tag $TAG --publish --deb-rev N."
    # Best effort: fails when the label already exists, or lacks permission;
    # subsequent gh calls report real failures instead of swallowing them.
    gh label create ppa-verify \
        --description "PPA publication verification failure" \
        --color b60205 >/dev/null 2>&1 || true
    if ! existing=$(gh issue list --state open --label ppa-verify --search "in:title $title" --json number -q '.[0].number'); then
        echo "check-ppa-published: gh issue list failed; not creating an issue" >&2
    elif [ -n "$existing" ]; then
        gh issue comment "$existing" --body "$body" >/dev/null ||
            echo "check-ppa-published: gh issue comment failed" >&2
    else
        gh issue create --title "$title" --label ppa-verify --body "$body" >/dev/null ||
            echo "check-ppa-published: gh issue create failed" >&2
    fi
fi

exit 1
