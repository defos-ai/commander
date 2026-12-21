#!/usr/bin/env bash
# Release version checks for Defos repositories, run through the local
# release-version action (.github/actions/release-version). A version tag is the only source of a release's
# version; these checks fail a release when anything disagrees with it.
#
#   release-version.sh source VERSION [PACKAGE_TAG...]
#       The version is vMAJOR.MINOR.PATCH and its release note exists. No
#       workflow input defaults to a version, no tracked file outside
#       docs/releases and package manifests (go.mod, go.work, pyproject.toml,
#       package.json and their lock files) names it, and every go.mod requirement on this
#       repository's own modules is VERSION. With GH_REPO: the version tag
#       points at GITHUB_SHA, in CI the run is on the version tag and that
#       commit is on the default branch, and each go.work module's
#       <dir>/VERSION tag and each PACKAGE_TAG, which the release publishes, is
#       unused or points at GITHUB_SHA.
#   release-version.sh assets VERSION DIR
#       agent.yaml in DIR declares VERSION, every executable embeds it, and the
#       linux/amd64 executable prints exactly VERSION for --version.
#   release-version.sh license VERSION DIR
#       Every linux/amd64 executable in DIR prints the repository's LICENSE
#       byte for byte for --license.
#   release-version.sh image VERSION IMAGE_REFERENCE
#       Every platform of the image carries the org.opencontainers.image.version
#       label VERSION.
set -euo pipefail

fail() {
    echo "release-version: $*" >&2
    exit 1
}

usage() {
    echo 'usage: release-version.sh source VERSION [PACKAGE_TAG...] | assets VERSION DIR | license VERSION DIR | image VERSION IMAGE_REFERENCE' >&2
    exit 2
}

[[ $# -ge 2 ]] || usage
command=$1
version=$2
shift 2

[[ "$version" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ && "$version" != v0.0.0 ]] ||
    fail "version must be vMAJOR.MINOR.PATCH and not v0.0.0: $version"

repository() {
    local name=${GITHUB_REPOSITORY:-${GH_REPO:-}}
    if [[ -z "$name" ]]; then
        name=$(git remote get-url origin | sed -E 's#^.*github\.com[:/]##; s#\.git$##')
    fi
    echo "${name,,}"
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

tag_commit() {
    local ref sha
    ref=$(gh api "repos/$GH_REPO/git/ref/tags/$1" 2> /dev/null) || return 1
    sha=$(jq -er '.object.sha' <<< "$ref")
    if [[ $(jq -er '.object.type' <<< "$ref") == tag ]]; then
        sha=$(gh api "repos/$GH_REPO/git/tags/$sha" --jq '.object.sha')
    fi
    echo "$sha"
}

check_source() {
    local repo note="docs/releases/note-$version.md" found
    repo=$(repository)
    test -s "$note" || fail "missing $note; write the release note before releasing $version"

    # Only the Make release input may carry a default, and it is "latest".
    found=$(git grep -n -E "default: *['\"]?v[0-9]+\.[0-9]+\.[0-9]+" -- .github/workflows || true)
    if [[ -n "$found" ]]; then
        echo "$found" >&2
        fail 'workflow inputs must not default to a version; Make release defaults to latest'
    fi

    # Dependency pins and Commander's versions may coincide with another repository's.
    local pattern="(^|[^0-9A-Za-z.])${version//./\\.}([^0-9A-Za-z]|$)"
    found=$(git grep -n -I -E "$pattern" -- . ':!docs/releases/' ':!go.mod' ':!go.sum' ':!**/go.mod' ':!**/go.sum' ':!go.work' ':!go.work.sum' \
        ':!pyproject.toml' ':!**/pyproject.toml' ':!uv.lock' ':!package.json' ':!**/package.json' ':!package-lock.json' ':!**/package-lock.json' \
        ':!third_party/' ':!.github/actions/' || true)
    # Pinned actions carry their own repository's version.
    found=$(grep -v -E '^[^:]+:[0-9]+:[[:space:]]*(-[[:space:]]*)?uses:[[:space:]]*[^[:space:]]+@v[0-9]' <<< "$found" || true)
    if [[ "$repo" != */commander ]]; then
        found=$(grep -v -i -E 'defos-ai/commander/|commander_version|commander[ -]v[0-9]' <<< "$found" || true)
    fi
    if [[ -n "$found" ]]; then
        echo "$found" >&2
        fail "$version is written outside docs/releases; the release tag is its only source"
    fi

    # Every requirement on this repository's own modules is bumped to the release.
    local file module required
    while IFS= read -r file; do
        while read -r module required; do
            [[ "$module" == "github.com/$repo" || "$module" == "github.com/$repo/"* ]] || continue
            [[ "$required" == "$version" ]] || fail "$file requires $module $required, not $version"
        done < <(awk '
            /^require[[:space:]]*\(/ { block = 1; next }
            block && /^\)/ { block = 0; next }
            block { print $1, $2; next }
            /^require[[:space:]]+[^(]/ { print $2, $3 }
        ' "$file")
    done < <(git ls-files 'go.mod' '**/go.mod')

    [[ -n "${GH_REPO:-}" ]] || {
        echo "release-version: GH_REPO is not set; skipping tag checks" >&2
        return
    }
    : "${GITHUB_SHA:?}"
    if [[ "${GITHUB_ACTIONS:-}" == true ]]; then
        [[ "${GITHUB_REF:-}" == "refs/tags/$version" ]] ||
            fail "releases run on their version tag; run Make release from the default branch to resolve $version"
        local branch status
        branch=$(gh api "repos/$GH_REPO" --jq '.default_branch')
        status=$(gh api "repos/$GH_REPO/compare/$branch...$GITHUB_SHA" --jq '.status')
        [[ "$status" == identical || "$status" == behind ]] ||
            fail "$version points at $GITHUB_SHA, which is not on $branch"
    fi

    # The version tag must exist on this commit.
    local tag sha
    sha=$(tag_commit "$version") || fail "missing tag $version"
    [[ "$sha" == "$GITHUB_SHA" ]] || fail "tag $version points at $sha, not $GITHUB_SHA"
    # Module and package tags, published by the release, must be unused or
    # already on this commit.
    while IFS= read -r tag; do
        [[ -n "$tag" ]] || continue
        if sha=$(tag_commit "$tag"); then
            [[ "$sha" == "$GITHUB_SHA" ]] || fail "tag $tag already points at $sha, not $GITHUB_SHA"
        fi
    done < <(module_directories | sed "s#\$#/$version#"; printf '%s\n' "$@")
}

# Downloaded artifacts lose the executable bit, so run a private copy.
run_executable() {
    local file=$1 copy status=0
    shift
    copy=$(mktemp)
    cp "$file" "$copy"
    chmod +x "$copy"
    "$copy" "$@" || status=$?
    rm -f "$copy"
    return "$status"
}

check_assets() {
    [[ $# -eq 1 ]] || usage
    local dir=$1
    test -d "$dir" || fail "missing asset directory $dir"
    grep -Eq "^version: \"?${version//./\\.}\"?$" "$dir/agent.yaml" ||
        fail "$dir/agent.yaml does not declare version $version"

    local file native='' count=0
    for file in "$dir"/*; do
        if [[ ! -f "$file" ]] || ! grep -q ': go[0-9]' <<< "$(go version "$file" 2> /dev/null)"; then
            continue
        fi
        count=$((count + 1))
        grep -aqF "$version" "$file" || fail "$file does not embed $version"
        case $(basename "$file") in
        *linux_amd64 | *linux-amd64) native=$file ;;
        esac
    done
    [[ $count -gt 0 ]] || fail "no executables in $dir"
    [[ -n "$native" ]] || fail "no linux/amd64 executable in $dir"
    local reported
    reported=$(run_executable "$native" --version)
    [[ "$reported" == "$version" ]] || fail "$native reports '$reported', not $version"
}

check_image() {
    [[ $# -eq 1 ]] || usage
    local reference=$1 labels
    labels=$(docker buildx imagetools inspect "$reference" --format '{{json .Image}}' |
        jq -c '[.. | objects | select(has("config")) | .config.Labels["org.opencontainers.image.version"]] | unique')
    [[ "$labels" == "[\"$version\"]" ]] || fail "$reference has version labels $labels, not $version"
}

check_license() {
    [[ $# -eq 1 ]] || usage
    local dir=$1 file printed count=0
    test -d "$dir" || fail "missing asset directory $dir"
    test -f LICENSE || fail "missing LICENSE in the repository root"
    printed=$(mktemp)
    for file in "$dir"/*linux_amd64 "$dir"/*linux-amd64; do
        if [[ ! -f "$file" ]] || ! grep -q ': go[0-9]' <<< "$(go version "$file" 2> /dev/null)"; then
            continue
        fi
        count=$((count + 1))
        run_executable "$file" --license > "$printed" || fail "$file --license failed"
        cmp -s LICENSE "$printed" || fail "$file --license does not print LICENSE"
    done
    rm -f "$printed"
    [[ $count -gt 0 ]] || fail "no linux/amd64 executables in $dir"
}

case $command in
source) check_source "$@" ;;
assets) check_assets "$@" ;;
license) check_license "$@" ;;
image) check_image "$@" ;;
*) usage ;;
esac
