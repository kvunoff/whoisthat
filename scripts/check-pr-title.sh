#!/usr/bin/env bash
# Validate a pull-request title against Conventional Commits.
# Usage: scripts/check-pr-title.sh "<pr title>"
# Release commits created by bump.sh ("vX.Y.Z: summary") are not PR titles
# and are deliberately not accepted here; PR titles always use a type.
set -uo pipefail

title="${1:-}"
if [ -z "$title" ]; then
    printf 'check-pr-title: empty title\n' >&2
    exit 1
fi

# type(optional-scope)[!]: description
if printf '%s' "$title" | grep -qE '^(feat|fix|docs|build|test|refactor|chore|ci|perf|style|revert)(\([a-z0-9][a-z0-9._/-]*\))?!?: [^[:space:]].*'; then
    exit 0
fi

printf 'check-pr-title: not a Conventional Commit title: %s\n' "$title" >&2
printf 'expected: type(optional-scope): description, e.g. fix(core): bound subscription refresh\n' >&2
exit 1
