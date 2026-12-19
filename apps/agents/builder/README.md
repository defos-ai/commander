# Builder Agent

Build custom agents for internal workflows from explicit action contracts using
Codex. Review generated source, test/build results and recorded artifacts before
choosing whether to publish and release the agent on GitHub for deployment.

After starting a builder, ask Playground:

> Build an agent that counts words in supplied text.

## Run

Enable the optional Compose builder from the repository root:

```sh
docker compose --profile builder up --build --wait
```

Its image includes Git, Go and Codex CLI. All-in-one starts only spawner.

For a separate native builder, put Git, Go 1.26.7+ and Codex CLI on its executable
search path:

```sh
go run ./apps/agents/builder/cmd
```

Spawner's `inspect-agent` reports these prerequisites before launching a released
Builder. After launch, check its action readiness in Admin for missing tools or secrets.

Use the [controller's](../../controllers/README.md#quick-start) `BUS_URL` and
`STORAGE_URL`. For other flags, run the command with `--help`.

## Build an agent

1. Describe the behavior and expected inputs/outputs in Playground.
2. Supply `OPENAI_API_KEY` through the secret form when asked.
3. Review the generated agent and download its `source.tar.gz` artifact in Admin.

The `build-agent` mission defines action contracts, checks out the
[example template](https://github.com/defos-ai/commander-example-agent), generates
code, and runs Go and package checks.
Failed checks preserve the workspace for revision. Review the generated tests
and behavior before deploying it.

Use MCP `operation_logs`, optionally filtered by `task_id`, to follow builder
stages and periodic “still running” updates. Set `order: "desc"` to read recent
entries. Progress logging is best effort; use the saved task result to determine
the outcome.

For direct MCP use, read `describe_mission` for `build-agent` and
`describe_action` for each action's input schema. Checkout and build must run on
the workspace's owning builder. Assign checkout with `{}`, then resolve its
continuation with build's requested instructions and actions. The controller
retains the workspace session and routes the build; session IDs are output metadata.

## Publish source

After a successful build, choose whether to publish to `owner/repository`.
You can finish with the source artifact alone.

- Choose **Public** to share the agent, or **Private**.
- Supply `GITHUB_TOKEN` through the secret form. It needs permission to create
  the repository and write its contents.
- Use a new or empty repository; conflicting history is rejected.

To set a default visibility, configure `BUILDER_DEFAULT_REPO_VISIBILITY=public`
or `private` on the builder. An explicit choice overrides it.

## Release the generated agent

Choose a version after publishing: `v0.1.0` for a new agent, whose source
carries `docs/releases/note-v0.1.0.md`. The release fails before building
without the matching note. The release action tags the reviewed commit with that
version (or accepts the tag the repository's **Bump version** workflow already
put there), runs **Make release** on the tag and returns a verified package
reference when it succeeds. Keep the default branch at the reviewed commit until
dispatch; an existing tag on another commit stops the release.

The token also needs **Actions: write** and **Contents: write** (to create the
version tag). Grant the repository access to any existing GHCR package it publishes.

For a failed workflow, open its run link and retry failed jobs in that same run.
If dispatch was uncertain, inspect GitHub before requesting another release.

After release, choose **Install** or **Finish**. Installation checks the new
agent's readiness; its failure leaves your build and release available.

## Secrets

Enter model and GitHub tokens in Playground's secret form or Admin's
**Secrets** page; never paste them into chat or action inputs.

The controller delivers requested values; builders do not need an encryption key
for managed secrets. See [shared secrets](../../../docs/features/secrets.md).

## Workspaces and execution

| Deployment | Workspace storage |
| --- | --- |
| Compose (`builder` profile) | `builder-state` volume; retained across container recreation |
| Separate builder | `state/builder-workspaces`; override with `BUILDER_WORKSPACE_DIR` |

Use Admin **Sessions** to close a workspace session. Closing stops active checkout
or build work and prevents further use; it retains completed source on disk.
Sessions belong to one running builder process. After losing that owner, use a
new checkout rather than passing its workspace ID to another builder.

Use a builder deployment you trust to execute generated code. Codex uses its
workspace sandbox, but Go tests and builds run as the builder's operating-system
user. Package checks verify declarations and structure; release CI must still
pass native and Docker builds.

For installing a released builder elsewhere, see [agent packages](../../../docs/agent-packages.md).

## Development

From the repository root:

```sh
go test -race -count=1 -timeout=3m ./apps/agents/builder/...
go vet ./apps/agents/builder/...
```

Tests use local fixtures without paid model requests. See [AGENTS.md](AGENTS.md)
for implementation contracts and [agent development](../README.md#development-and-testing).

Explore [11 practical Commander use cases](https://github.com/defos-ai/commander/blob/main/docs/use-cases.md):
security operations, authorized security testing, compliance monitoring,
multi-agent development, incident response, prospect research and outreach,
competitive intelligence, data processing, ticket resolution, infrastructure
monitoring and long-running research for universities and R&D centers.
