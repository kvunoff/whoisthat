#!/usr/bin/env bash
# Gate: a PR that changes product code must touch documentation.
#
# Usage: scripts/check-docs-changed.sh [base-ref]   (default: origin/main)
# Override: set PR_LABELS to a comma/space separated label list containing
# "no-docs" (CI does this from the PR labels).
#
# Test-only changes (Go *_test.go, testdata, tests/ dirs) do not count as
# product code. Documentation counts as docs/**, README.md, CONTRIBUTING.md.
set -uo pipefail

ROOT=$(git rev-parse --show-toplevel 2>/dev/null || true)
if [ -z "$ROOT" ]; then
    ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
fi
cd "$ROOT" || exit 1

base="${1:-origin/main}"
if ! git rev-parse -q --verify "$base" >/dev/null 2>&1; then
    echo "check-docs-changed: base ref '$base' not found (fetch it first)" >&2
    exit 1
fi

case ",${PR_LABELS:-}," in
    *,no-docs,*) echo "check-docs-changed: no-docs label present, skipping"; exit 0 ;;
esac
case " ${PR_LABELS:-} " in
    *" no-docs "*) echo "check-docs-changed: no-docs label present, skipping"; exit 0 ;;
esac

changed=$(git diff --name-only "${base}...HEAD" 2>/dev/null || git diff --name-only "$base" HEAD)
if [ -z "$changed" ]; then
    echo "check-docs-changed: no changes against $base"
    exit 0
fi

code=$(printf '%s\n' "$changed" |
    grep -E '^(src/|core/core/)' |
    grep -vE '(_test\.go$|_test\.rs$|^tests/|/testdata/)' || true)
docs=$(printf '%s\n' "$changed" |
    grep -E '^(docs/|README\.md$|CONTRIBUTING\.md$)' || true)

if [ -n "$code" ] && [ -z "$docs" ]; then
    echo "check-docs-changed: product code changed without documentation:" >&2
    printf '  %s\n' $code >&2
    echo "Update the canonical docs page in this PR, or add the no-docs label with justification." >&2
    exit 1
fi

echo "check-docs-changed: ok (code changed: $([ -n "$code" ] && echo yes || echo no), docs changed: $([ -n "$docs" ] && echo yes || echo no))"
