# Working on release documentation

Inherit the [repository guide](../../AGENTS.md). [README.md](README.md) owns the
release instructions and version index; `next.md` holds the unreleased notes
and `note-vX.Y.Z.md` files own versioned notes.

- Write new notes only in `next.md`, using the literal `vNEXT` for the version;
  Make release renames it to the version's note and links it from the index.
  Preserve historical notes.
- Current releases require exact `## Commander vNEXT`,
  `## Commander builder agent vNEXT` and `## Commander spawner agent vNEXT`
  headings in `next.md`. Keep package notes self-contained; the publication
  workflow extracts those sections through [release-notes.sh](../../.github/scripts/release-notes.sh).
- Use absolute links in note bodies because they are also GitHub release
  descriptions. Keep README links relative to this directory.
- [Release readiness](../../.github/tests/release_test.go) validates the matching
  version file before publication. Never substitute the README index for that file.
- The version tag is the only source of a release version. Every push to `main`
  gets the next patch tag; Make release has one optional `version` input (empty
  for that next patch), prepares and tags a new version on top of `main`, and
  publishes only from its run on the version tag. Its `prepare` job
  blocks the release without the note, with any internal `go.mod` requirement
  on another version, or with a module tag on another commit; it publishes the module tags. Only this
  directory, `go.mod`/`go.sum` and `go.work(.sum)` may name the version; keep
  `vX.Y.Z` placeholders elsewhere.

For documentation moves, check incoming links, anchors and README/AGENTS pairing.
Validate note selection from the repository root with:

```sh
RELEASE_VERSION=vX.Y.Z go test -count=1 -timeout=1m -run '^TestReleaseNotes$' ./.github/tests/release_test.go
```
