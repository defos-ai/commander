# Release Commander

Commander and every module in [go.work](../../go.work) share one stable
`v0.X.Y` or `v1.X.Y` version. The version tag is its only source: every push
to `main` gets the next patch tag `vX.Y.Z`, and **Make release** publishes a
tagged version, adding `<module-directory>/vX.Y.Z` for each module. Go modules
therefore only get released versions.

## Release notes

<!-- release notes -->
- [v0.10.0](note-v0.10.0.md)
- [v0.9.2](note-v0.9.2.md)
- [v0.9.1](note-v0.9.1.md)
- [v0.9.0](note-v0.9.0.md)
- [v0.8.0](note-v0.8.0.md)
- [v0.7.1](note-v0.7.1.md)
- [v0.7.0](note-v0.7.0.md)
- [v0.6.1](note-v0.6.1.md)
- [v0.6.0](note-v0.6.0.md)
- [v0.5.1](note-v0.5.1.md)
- [v0.5.0](note-v0.5.0.md)
- [v0.4.1](note-v0.4.1.md)
- [v0.4.0](note-v0.4.0.md)
- [v0.3.0](note-v0.3.0.md)
- [v0.2.0](note-v0.2.0.md)
- [v0.1.0](note-v0.1.0.md)

## Prepare and validate

A release is blocked unless its tagged commit carries the release note and
bumped modules. Make release prepares that commit; you only write the notes:

1. Write `docs/releases/next.md` with `## Commander vNEXT`,
   `## Commander builder agent vNEXT` and `## Commander spawner agent vNEXT`
   sections, using the literal `vNEXT` wherever the version goes. Include
   upgrade requirements for saved state and external agents; each section
   becomes that package's release description.
2. Do not write a version number anywhere; docs use `vX.Y.Z` placeholders.
3. Merge it to `main`. To preview the release commit locally, run the command
   below, then run the local module check with `vX.Y.Z` replaced, and discard
   the changes:

```sh
bash .github/actions/version-tags/version-tags.sh prepare vX.Y.Z
RELEASE_VERSION=vX.Y.Z go test -count=1 -failfast -timeout=10m -v ./.github/tests/release_test.go
```

The local check does not replace the full CI pipeline. Review the
[Release readiness tests](../../.github/workflows/test-release.yml) for the required suites.

## Publish

1. Open **Actions → Make release** on `main`.
2. Keep `next`, the newest tag plus one patch, or enter a new
   `vMAJOR.MINOR.PATCH` for a minor or major release. `latest` or an existing
   tag re-runs a release already tagged.
3. Select **Run workflow**. For a new version, it turns `next.md` into
   `note-<version>.md` with `vNEXT` replaced, links it from the
   [version index](#release-notes), sets every internal Commander requirement in
   each `go.mod` and `go.work` to the version, and has GitHub commit that as a
   verified commit on top of the `main` commit the run started from. Because
   `main` requires a review, the commit goes to a new `release/<version>`
   branch. It tags that commit, starts a second **Make release** run on the
   tag, which validates, builds and publishes, and opens a **Release
   <version>** pull request into `main`.
4. Wait for validation, native builds, images and release assets to complete.
5. Confirm the root release is **Latest** and the expected images have `stable` tags.
6. Merge the **Release <version>** pull request with a merge commit, not squash
   or rebase, so the tagged release commit is part of `main`. Until then
   `next.md` is still on `main`; don't start another release before merging.

The tag run fails before building when `docs/releases/note-<version>.md` is
missing, a `go.mod` requires another Commander version, a module tag already
points at another commit, a workflow input defaults to a version, or the version is
written outside `docs/releases/`, `go.mod`, `go.sum` and `go.work`. Fix it in a
new commit and release a new version; tags never move.

[Bump version](../../.github/workflows/bump-version.yml) and Make release use the
[version-tags](../../.github/actions/version-tags) and
[release-version](../../.github/actions/release-version) actions. Do not create tags manually or trigger individual
publishing workflows.

### If a job fails

Rerun failed jobs **in the same workflow run**. Do not overwrite published assets
or delete and recreate tags. Images and tags may already exist even if a later job
failed. `stable` and Latest move only after the complete release publishes;
older maintenance releases do not move them backward.

## Native binaries

From v0.3.0, the root release includes `commander_<os>_<arch>` and
`commander-admin_<os>_<arch>` for Linux, macOS and Windows on amd64 and arm64.
Download standalone builder and spawner binaries from their
[agent package releases](#agent-packages). The existing v0.2.0 release also
includes copies of those agent binaries.

Windows filenames end in `.exe`; macOS uses `darwin`. `LICENSE` and
`checksums.txt` accompany the binaries. Binaries are unsigned; macOS builds are
not notarized.

From v0.9.0, the root release publishes `install.sh` and `install.ps1` in its
assets and checksum file. They select the native Commander binary and install it to a
user-owned directory. See the [installer guide](../installation.md); existing
releases keep their original assets.

Commander and Admin embed the built frontend; `commander-admin serve` starts
the standalone UI. For Commander download and run commands, use
the [installation guide](../installation.md#direct-downloads). Use `releases/latest/download/<filename>`
for the current release, or `releases/download/<version>/<filename>` to pin one.

## Agent packages

The publication workflow also creates separate builder and spawner package releases:

| Package reference | Release tag |
| --- | --- |
| `github.com/defos-ai/commander/apps/agents/builder@vX.Y.Z` | `apps/agents/builder/vX.Y.Z` |
| `github.com/defos-ai/commander/apps/agents/spawner@vX.Y.Z` | `apps/agents/spawner/vX.Y.Z` |

Each contains its six native binaries, `agent.yaml`, `LICENSE` and `checksums.txt`.
Both support Docker on `linux/amd64`. These references become installable after
publication completes. Verify the assets before announcing a package as
installable; existing releases are not updated.
See [packaging your own agent](../agent-packages.md#release-manifest).

## Docker images

Images use `ghcr.io/defos-ai/<name>:<version>` and a moving `stable` tag:

| Image | Use |
| --- | --- |
| `commander-aio` | Playground, Admin and local hosts in one container |
| `commander-playground` | Playground client for an existing MCP server |
| `commander-admin` | Admin UI and CLI; defaults to `serve` |
| `commander-api` | HTTP API |
| `commander-mcp` | MCP server |
| `commander-controller` | Default controller |
| `commander-builder-agent` | Agent builder |
| `commander-spawner-agent` | Agent spawner |

Images are `linux/amd64`. Pin versions or digests when deploying several components
together. Web and browser agents publish from their own repositories; Commander
does not publish or promote their images.

### Registry setup

Before the first release:

- Allow Actions to write repository contents and packages.
- Grant this repository Actions access to any existing GHCR packages it publishes.
- Make packages public if anonymous users should pull them; new GHCR packages
  default to private.

For `permission_denied: write_package`, check the package's Actions access before
retrying the failed job. See [GitHub's registry guide](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry).
