#!/usr/bin/env bash
# Version tags for Defos repositories, run through the local
# version-tags action (.github/actions/version-tags).
#
#   version-tags.sh push
#       Tag GITHUB_SHA with the next patch version (v0.1.0 when the repository
#       has none), or with the version go.work modules already require of each
#       other when that is newer. Runs on every push to the default branch.
#   version-tags.sh resolve VERSION
#       Print the version Make release publishes. "next" is the newest tag plus
#       one patch (v0.1.0 without tags); a new vMAJOR.MINOR.PATCH must be newer
#       than every tag. A new version is prepared on GITHUB_SHA, the head of the
#       default branch: the release commit is created on top of it through the
#       GitHub API, so it is verified and fails if the branch moved, and the
#       version tag is created on that commit. "latest" (the newest tag) or an
#       existing version is released as it is.
#   version-tags.sh prepare VERSION
#       Prepare the working tree for VERSION without committing:
#       docs/releases/next.md becomes note-VERSION.md with every vNEXT replaced,
#       docs/releases/README.md gets "- [VERSION](note-VERSION.md)" below its
#       "<!-- release notes -->" line, requirements on the repository's own Go
#       modules become VERSION, and .github/scripts/prepare-release.sh VERSION
#       runs when it exists.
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
    if grep -Eq "$pattern" <<< "$(git tag --points-at "$commit")"; then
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

notes=docs/releases

# Module paths of every go.mod in the repository: its own modules.
own_modules() {
    local file
    for file in $(git ls-files 'go.mod' '**/go.mod'); do
        awk '$1 == "module" { print $2; exit }' "$file"
    done
}

prepare() {
    local version=$1
    local next=$notes/next.md note=$notes/note-$version.md index=$notes/README.md
    [[ -f "$next" ]] || fail "write $next with the release notes, using vNEXT for the version, before releasing"
    grep -q '[^[:space:]]' "$next" || fail "$next is empty"
    [[ ! -e "$note" ]] || fail "$note already exists"
    sed "s/vNEXT/$version/g" "$next" > "$note"
    rm "$next"
    if [[ -f "$index" ]] && grep -qx '<!-- release notes -->' "$index"; then
        awk -v entry="- [$version](note-$version.md)" '{ print } $0 == "<!-- release notes -->" { print entry }' \
            "$index" > "$index.tmp"
        mv "$index.tmp" "$index"
    fi

    local module file escaped
    while IFS= read -r module; do
        [[ -n "$module" ]] || continue
        escaped=$(sed 's/[.[\*^$/]/\\&/g' <<< "$module")
        for file in $(git ls-files 'go.mod' '**/go.mod' 'go.work' '**/go.work'); do
            sed -i -E "s/^([[:space:]]*((require|replace)[[:space:]]+)?)${escaped}[[:space:]]+v[^[:space:]]+/\1$escaped $version/" "$file"
        done
    done < <(own_modules)

    if [[ -f .github/scripts/prepare-release.sh ]]; then
        bash .github/scripts/prepare-release.sh "$version" || fail ".github/scripts/prepare-release.sh failed"
    fi
}

# Commit the prepared tree on top of GITHUB_SHA and tag it. GitHub creates the
# commit (verified) and refuses it if the branch no longer points at
# GITHUB_SHA. A protected branch (one that requires reviews) does not take the
# commit directly: it goes to a new release/<version> branch, is tagged and
# released from there, and a pull request into the branch is opened to merge
# it with a merge commit. VERSION_TAGS_GIT_COMMIT=1 commits and pushes with git
# instead, for tests, and VERSION_TAGS_PROTECTED=1 then simulates protection.
release_commit() {
    local version=$1 base=${GITHUB_SHA:?} branch=${GITHUB_REF_NAME:-main} commit target protected
    [[ "$(git rev-parse HEAD)" == "$base" ]] || fail "the checkout is not GITHUB_SHA"
    git add -A
    if [[ "${VERSION_TAGS_GIT_COMMIT:-}" == 1 ]]; then
        git commit -q -m "Release $version"
        if [[ "${VERSION_TAGS_PROTECTED:-}" == 1 ]]; then
            git push -q origin "HEAD:refs/heads/release/$version" || fail "release/$version already exists"
        else
            git push -q origin "HEAD:refs/heads/$branch" || fail "$branch moved; run Make release again"
        fi
        create_tags "$version" "$(git rev-parse HEAD)"
        return
    fi
    local repository=${GITHUB_REPOSITORY:?} payload status path
    protected=$(gh api "repos/$repository/branches/$branch" --jq 'if .protected then 1 else 0 end') ||
        fail "could not read $branch"
    target=$branch
    if [[ "$protected" == 1 ]]; then
        target=release/$version
        gh api "repos/$repository/git/refs" -f "ref=refs/heads/$target" -f "sha=$base" > /dev/null ||
            fail "could not create $target; delete it if an earlier release attempt left it"
    fi
    payload=$(mktemp)
    {
        echo '{"additions":['
        local first=1
        while IFS=$'\t' read -r status path; do
            [[ "$status" == D ]] && continue
            [[ $first == 1 ]] || echo ','
            first=0
            jq -n --arg path "$path" --arg contents "$(base64 -w0 < "$path")" '{path: $path, contents: $contents}'
        done < <(git diff --cached --no-renames --name-status)
        echo '],"deletions":['
        first=1
        while IFS=$'\t' read -r status path; do
            [[ "$status" == D ]] || continue
            [[ $first == 1 ]] || echo ','
            first=0
            jq -n --arg path "$path" '{path: $path}'
        done < <(git diff --cached --no-renames --name-status)
        echo ']}'
    } | jq --arg repository "$repository" --arg branch "$target" --arg base "$base" --arg headline "Release $version" '{
        query: "mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input: $input) { commit { oid } } }",
        variables: {input: {
            branch: {repositoryNameWithOwner: $repository, branchName: $branch},
            expectedHeadOid: $base,
            message: {headline: $headline},
            fileChanges: .
        }}
    }' > "$payload"
    commit=$(gh api graphql --input "$payload" --jq '.data.createCommitOnBranch.commit.oid') ||
        fail "could not commit the release to $target; if it moved, run Make release again"
    rm -f "$payload"
    [[ "$commit" =~ ^[0-9a-f]{40}$ ]] || fail "GitHub returned no release commit"
    gh api "repos/$repository/git/refs" -f "ref=refs/tags/$version" -f "sha=$commit" > /dev/null ||
        fail "could not tag $commit as $version"
    echo "Release commit $commit tagged $version." >&2
    [[ "$protected" == 1 ]] || return 0
    local body="Make release prepared and tagged $version on this branch because $branch is protected. Merge with a merge commit, not squash or rebase, so the tagged release commit stays in $branch's history."
    if gh pr create -R "$repository" --base "$branch" --head "$target" --title "Release $version" --body "$body" >&2; then
        return 0
    fi
    echo "version-tags: open a pull request from $target into $branch: https://github.com/$repository/compare/$branch...$target" >&2
    [[ -z "${GITHUB_STEP_SUMMARY:-}" ]] ||
        echo "Merge [$target](https://github.com/$repository/compare/$branch...$target) into $branch with a merge commit." >> "$GITHUB_STEP_SUMMARY"
}

resolve() {
    local requested=$1 latest version
    git fetch --quiet --force --tags origin
    latest=$(latest_version)
    case $requested in
    latest)
        [[ -n "$latest" ]] || fail 'no version tag exists yet; enter a version'
        echo "$latest"
        return
        ;;
    next)
        if [[ -n "$latest" ]]; then version=$(next_patch "$latest"); else version=v0.1.0; fi
        ;;
    *)
        [[ "$requested" =~ $pattern && "$requested" != v0.0.0 ]] ||
            fail "version must be next, latest or vMAJOR.MINOR.PATCH: $requested"
        if git rev-parse -q --verify "refs/tags/$requested" > /dev/null; then
            echo "$requested"
            return
        fi
        if [[ -n "$latest" ]] && ! newer "$requested" "$latest"; then
            fail "$requested is older than $latest and has no tag"
        fi
        version=$requested
        ;;
    esac
    git rev-parse -q --verify "refs/tags/$version" > /dev/null && fail "$version is already tagged"
    prepare "$version"
    release_commit "$version"
    echo "$version"
}

case ${1:-} in
push)
    [[ $# -eq 1 ]] || fail 'usage: version-tags.sh push'
    push_tag
    ;;
resolve)
    [[ $# -eq 2 ]] || fail 'usage: version-tags.sh resolve next|latest|vMAJOR.MINOR.PATCH'
    resolve "$2"
    ;;
prepare)
    [[ $# -eq 2 && "$2" =~ $pattern ]] || fail 'usage: version-tags.sh prepare vMAJOR.MINOR.PATCH'
    prepare "$2"
    ;;
*) fail 'usage: version-tags.sh push | resolve next|latest|vMAJOR.MINOR.PATCH | prepare vMAJOR.MINOR.PATCH' ;;
esac
