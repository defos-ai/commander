#!/usr/bin/env bash
# Version tags for Defos repositories, run through the local
# version-tags action (.github/actions/version-tags).
#
#   version-tags.sh push
#       Tag GITHUB_SHA with the next patch version (v0.1.0 when the repository
#       has none), or with the version go.work modules already require of each
#       other when that is newer. Runs on every push to the default branch.
#   version-tags.sh resolve VERSION
#       Print the version Make release publishes: "latest" is the newest
#       version tag; an existing version is itself; a new version must be
#       newer than every tag and is tagged on GITHUB_SHA first.
#
# Only the root vMAJOR.MINOR.PATCH tag is created here, and tags are never
# moved. Module, package and component tags (<directory>/vMAJOR.MINOR.PATCH)
# are published by the repository's Make release, so they exist only for
# released versions.
set -euo pipefail

pattern='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'

fail() {
    echo "version-tags: $*" >&2
    exit 1
}

latest_version() {
    git tag -l 'v*' | grep -E "$pattern" | sort -V | tail -1 || true
}

# Nested Go module directories, from go.work's use directives.
module_directories() {
    [[ -f go.work ]] || return 0
    awk '
        /^use[[:space:]]*\(/ { block = 1; next }
        block && /^\)/ { block = 0; next }
        block { print $1; next }
        /^use[[:space:]]+[^(]/ { print $2 }
    ' go.work | sed -e 's#^\./##' -e 's#/$##' | grep -v -x -e '' -e '\.' || true
}

# Create the version tag on commit, failing if it points elsewhere.
create_tags() {
    local version=$1 commit=$2 existing
    if existing=$(git rev-parse -q --verify "refs/tags/$version^{commit}"); then
        [[ "$existing" == "$commit" ]] || fail "tag $version already points at $existing, not $commit"
        return
    fi
    git tag "$version" "$commit"
    git push origin "refs/tags/$version"
}

# The highest version that go.work modules require of each other. A version
# tag must not be older, or its modules would require siblings that don't exist.
required_version() {
    local directory modules=() file
    while IFS= read -r directory; do
        [[ -f "$directory/go.mod" ]] && modules+=("$(awk '$1 == "module" { print $2; exit }' "$directory/go.mod")")
    done < <(module_directories; [[ -f go.work ]] && echo .)
    [[ ${#modules[@]} -gt 0 ]] || return 0
    for file in $(git ls-files 'go.mod' '**/go.mod'); do
        awk '
            /^require[[:space:]]*\(/ { block = 1; next }
            block && /^\)/ { block = 0; next }
            block { print $1, $2; next }
            /^require[[:space:]]+[^(]/ { print $2, $3 }
        ' "$file"
    done | awk -v list="${modules[*]}" '
        BEGIN { n = split(list, names, " "); for (i = 1; i <= n; i++) own[names[i]] = 1 }
        ($1 in own) { print $2 }
    ' | grep -E "$pattern" | sort -V | tail -1 || true
}

newer() {
    [[ "$1" != "$2" && "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1)" == "$1" ]]
}

next_patch() {
    local latest=$1 major minor patch
    IFS=. read -r major minor patch <<< "${latest#v}"
    echo "v$major.$minor.$((patch + 1))"
}

push_tag() {
    local commit=${GITHUB_SHA:?} latest
    git fetch --quiet --force --tags origin
    if git tag --points-at "$commit" | grep -Eq "$pattern"; then
        echo "$commit already has a version tag." >&2
        return
    fi
    latest=$(latest_version)
    if [[ -z "$latest" ]]; then
        local first
        first=$(required_version)
        newer "${first:-v0.0.0}" v0.1.0 || first=v0.1.0
        create_tags "$first" "$commit"
        echo "$first"
        return
    fi
    if git merge-base --is-ancestor "$commit" "$latest^{commit}"; then
        echo "$commit is already included in $latest." >&2
        return
    fi
    local next required
    next=$(next_patch "$latest")
    required=$(required_version)
    if [[ -n "$required" ]] && newer "$required" "$next"; then
        next=$required
    fi
    create_tags "$next" "$commit"
    echo "$next"
}

resolve() {
    local requested=$1 latest
    git fetch --quiet --force --tags origin
    latest=$(latest_version)
    if [[ "$requested" == latest ]]; then
        [[ -n "$latest" ]] || fail 'no version tag exists yet; enter a version'
        echo "$latest"
        return
    fi
    [[ "$requested" =~ $pattern && "$requested" != v0.0.0 ]] ||
        fail "version must be latest or vMAJOR.MINOR.PATCH: $requested"
    if git rev-parse -q --verify "refs/tags/$requested" > /dev/null; then
        echo "$requested"
        return
    fi
    if [[ -n "$latest" && "$(printf '%s\n%s\n' "$latest" "$requested" | sort -V | tail -1)" != "$requested" ]]; then
        fail "$requested is older than $latest and has no tag"
    fi
    create_tags "$requested" "${GITHUB_SHA:?}"
    echo "$requested"
}

case ${1:-} in
push)
    [[ $# -eq 1 ]] || fail 'usage: version-tags.sh push'
    push_tag
    ;;
resolve)
    [[ $# -eq 2 ]] || fail 'usage: version-tags.sh resolve latest|vMAJOR.MINOR.PATCH'
    resolve "$2"
    ;;
*) fail 'usage: version-tags.sh push | resolve latest|vMAJOR.MINOR.PATCH' ;;
esac
