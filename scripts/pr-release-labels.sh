#!/usr/bin/env bash
# Release-label helpers for pull requests.
#
#   pr-release-labels.sh compute "<PR title>" [changed-files-list]
#       Print the release label derived from the Conventional Commit title
#       and/or changed paths.
#   pr-release-labels.sh check "<comma-separated labels>"
#       Exit 0 when at least one release label is present.
set -uo pipefail

die() { printf 'pr-release-labels: %s\n' "$*" >&2; exit 1; }

is_dependency_file() {
    case "$1" in
        Cargo.lock|Cargo.toml|go.mod|go.sum|package.json|package-lock.json|\
        core/core/go.mod|core/core/go.sum)
            return 0
            ;;
        *) return 1 ;;
    esac
}

compute() {
    local title=${1:-} files_file=${2:-}
    local type="" scope="" dep=0 nonempty=0 all_dep=1 all_docs=1
    local f re='^([a-z]+)(\(([^)]*)\))?!?:[[:space:]]'

    if [[ "$title" =~ $re ]]; then
        type=${BASH_REMATCH[1]}
        scope=${BASH_REMATCH[3]:-}
    else
        case "$title" in
            Bump\ *) type=deps ;;
        esac
    fi

    case "$scope" in
        *deps*|*dependencies*) dep=1 ;;
    esac

    if [ -n "$files_file" ] && [ -f "$files_file" ]; then
        while IFS= read -r f; do
            [ -n "$f" ] || continue
            nonempty=1
            is_dependency_file "$f" || all_dep=0
            case "$f" in
                docs/*|README.md|CONTRIBUTING.md|SECURITY.md) ;;
                *) all_docs=0 ;;
            esac
        done < "$files_file"
    fi

    if [ "$dep" -eq 1 ] || [ "$type" = deps ] ||
       { [ "$nonempty" -eq 1 ] && [ "$all_dep" -eq 1 ]; }; then
        printf 'dependencies\n'
        return 0
    fi
    if [ "$type" = docs ] || { [ "$nonempty" -eq 1 ] && [ "$all_docs" -eq 1 ]; }; then
        printf 'documentation\n'
        return 0
    fi
    case "$type" in
        fix) printf 'bug\n' ;;
        feat) printf 'enhancement\n' ;;
        build|ci|test|chore|refactor|style|perf|revert) printf 'internal\n' ;;
        *) printf '\n' ;;
    esac
}

check() {
    local labels=${1:-}
    labels=$(printf '%s' "$labels" | tr -d ' ')
    case ",${labels}," in
        *,bug,*|*,enhancement,*|*,documentation,*|*,dependencies,*|*,internal,*|*,ignore-for-release,*)
            return 0
            ;;
    esac
    printf 'pr-release-labels: missing release label (need one of bug, enhancement, documentation, dependencies, internal, ignore-for-release; got "%s")\n' "$labels" >&2
    return 1
}

mode=${1:-}
case "$mode" in
    compute)
        shift
        compute "${1:-}" "${2:-}"
        ;;
    check)
        shift
        check "${1:-}"
        ;;
    *)
        die "usage: $0 compute <title> [files] | check <labels>"
        ;;
esac
