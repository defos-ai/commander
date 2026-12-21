# Spawner

Deploy published Commander agents into existing infrastructure as native
processes, Docker containers or Kubernetes Pods. Add capabilities to complex
missions, follow source-approval decisions and inspect the launch result and
registered action readiness before assigning work.

In Playground, ask:

> Inspect the browser agent's dependencies before installing it.

You can also supply a GitHub package URL without a source-list entry.
Repositories owned by `github.com/defos-ai` proceed automatically. For other
owners, `spawn-agent` asks Yes/No before accessing tokens or launching the
agent. Answer in Playground or Admin; after the default two-minute window, the
model may answer. Yes resumes the same execution; No prevents installation.
No owner trust is saved.

## Run

Compose and all-in-one include the spawner. To run it separately from source:

```sh
go run ./apps/agents/spawner/cmd --bus-url ./state/bus --storage-url ./state/storage
```

Use the controller's bus and artifact storage. Native mode is the default;
installed agents need their declared software dependencies in that execution environment.
Run with `--help` for flags, or see [release binaries](../../../docs/releases/README.md#native-binaries).

### Docker

Start the default Compose stack:

```sh
docker compose up --build --wait
```

Requested agents run as sibling Linux containers on Commander's network.
The spawner requires access to the host Docker daemon; give that access only
to a deployment you trust.

For a separate Docker-mode spawner, set `SPAWNER_RUNTIME=docker` and
`SPAWNER_DOCKER_NETWORK` to an existing network. Use AMQP and S3 addresses
reachable from child containers. See [deployment](../../../docs/deployment.md).

### Kubernetes

Run inside the cluster with `SPAWNER_RUNTIME=kubernetes` and configure:

| Setting | Value |
| --- | --- |
| `SPAWNER_KUBERNETES_NAMESPACE` | Required child namespace |
| `SPAWNER_KUBERNETES_SERVICE_ACCOUNT` | Required child ServiceAccount |
| `SPAWNER_KUBERNETES_CONFIG_MAP` | Required child ConfigMap reference |
| `SPAWNER_KUBERNETES_SECRET` | Required child Secret reference |
| `SPAWNER_KUBERNETES_POD_PREFIX` | Optional literal prefix; empty by default |
| `SPAWNER_KUBERNETES_IMAGE_PULL_SECRETS` | Optional comma-separated pull Secret references |

The spawner uses its mounted ServiceAccount credentials automatically. Its role
needs Pod `get`, `create` and `patch` permissions in the child namespace. Use an
AMQP/AMQPS `BUS_URL` and S3 `STORAGE_URL` for the spawner; the child Secret must
contain `BUS_URL` and `STORAGE_URL` for the same providers. The ConfigMap may supply
`AWS_REGION`, `AWS_ENDPOINT_URL_S3` and `S3_USE_PATH_STYLE`.

Children use UID/GID 1000, requests `100m/128Mi`, and limits `500m/512Mi`; choose
compatible images. Include any ServiceAccount pull Secret references in the
configured list so admission matches the launch policy. Child API-token mounting
is disabled. The official Builder package is not supported in Kubernetes yet.

Each child Pod carries the label `ai.defos.commander.agent-type` set to its package
manifest `type` (for example `inspector-agent`); select it in NetworkPolicies to
admit one kind of agent. Pods launched by earlier spawner versions lack it.

### During a mission

With multiple spawners, [choose the executor](../../../docs/features/agents.md#choose-a-spawner)
through the task's selector. Keep host filters outside the action input.

Use `inspect-agent` through the controller before launching when you need to
prepare host software or check declared platforms. It accepts the same `package`
and `visibility` fields as a single spawn, and returns an exact package reference,
dependency guidance, native platforms and any declared Docker image. Pass that
exact reference to `spawn-agent` after preparation. Inspection launches nothing
and does not approve installation; registration and readiness are checked later.

For native mode, prepare the spawner's execution environment. In Docker all-in-one
this is inside the container. Docker/Kubernetes prerequisites belong in the agent
image and deployment configuration; inspection does not verify their target platform.

Through MCP, read the `install-agent` mission and `spawn-agent` action schemas.
Start an `install-agent` operation and assign `spawn-agent` with the same input:

```json
{"package":"github.com/defos-ai/commander-example-agent@v0.2.0","visibility":"public"}
```

A GitHub URL or `@stable` selects the repository's promoted **Latest** release.
Use `@vMAJOR.MINOR.PATCH` to choose an exact version. Retrying the same execution
keeps its selected version.

For other owners, answer the question created by the running action. External
MCP clients must reread the operation at `fallback_at` before using
`answer_question`; Playground follows the waiting question automatically.
Do not dispatch another install while the action waits. Its task deadline still
applies. No approval ID or confirmation boolean belongs in action input.

Review the result and the new agent's action readiness, then complete installation.
Install agents in a separate operation before starting missions that need them.
Only run packages from authors you trust.

The result lists action readiness and missing requirements. An agent can be
installed while its actions still need host tools or configuration; follow the
agent's setup instructions. Use `describe_action` for its full schemas.

To request multiple instances, use `spawn-agent` with `count` from 1 to 100
(default 1):

```json
{"package":"github.com/defos-ai/commander-example-agent@v0.2.0","visibility":"public","count":3}
```

To launch every [listed source](../../../sources/README.md) with a tag, pass `tag`
instead of `package`; `count` then applies to each source:

```json
{"tag":"validation","count":1}
```

The controller dispatches one `spawn-agent` task per instance, each with its own
deadline, source approval and launch checkpoints. `install-agent` collects the
child results for one review; complete it with `agent_ids` and any limitations.
The batch output records requested work; inspect the child results for actual
launches. Use an exact version for the same release across all instances. The
100-instance limit applies to each batch, not the whole deployment.
On existing deployments, update the saved `install-agent` mission to the new
definition; seeding preserves existing missions.

Use MCP `operation_logs`, optionally filtered by `task_id`, to follow package
selection, preparation, launch reconciliation and registration waits. Long stages
emit periodic liveness updates. Use the saved task result and agent readiness to
assess the installation.

### Private GitHub packages

Pass `"visibility":"private"`. The spawner uses its `GITHUB_TOKEN` environment
variable, or opens the regular Playground/Admin secret form if none is set.
Never paste a token into chat. Public installations use anonymous downloads.

For Docker GHCR pulls, the token also needs package access; a classic personal
access token requires `read:packages`. Other registries use anonymous pulls.
Kubernetes uses image-pull Secrets independently of the package-download token.
See [GitHub's registry authentication guide](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry#authenticating-to-the-container-registry).

## Configuration

Compose and all-in-one set up the runtime and secret exchange automatically.
For a separate host:

| Setting | When to use it |
| --- | --- |
| `BUS_URL`, `STORAGE_URL` | Connect to the controller's providers |
| `SPAWNER_RUNTIME` | Select `native` (default), `docker` or `kubernetes` |
| `SPAWNER_DOCKER_NETWORK` | Select the Docker network; required in Docker mode |
| `SPAWNER_STATE_DIR` | Change native downloads and working directories from `state/spawner` |
| `GITHUB_TOKEN` | Preconfigure access to private GitHub packages |

Children receive provider settings. Agents request managed credentials from the
controller; Spawner never supplies the encryption key, including to builders.

Spawn results put runtime-specific identity in `runtime_details`: `pid` for
native processes, `container_id` for Docker containers, and `namespace`, `pod_name`
and `pod_uid` for Kubernetes. See the [runtime contract](AGENTS.md#kubernetes-runtime)
for ownership and recovery behavior.

## Stop or replace agents

Use [Admin, MCP or the HTTP API](../../../docs/features/agents.md) to request a
graceful stop. Wait for confirmed `stopped`, then install a pinned release in a
new operation and verify its fresh ID, reported version and action readiness.
Stopping leaves deployment resources and restart policies under host control.

- Native children stop with the spawner. In all-in-one, temporary state is
  removed on exit.
- Docker children keep running when the spawner stops. Follow
  [scoped teardown](../../../docs/deployment.md#stopping-and-resetting-agents)
  before `docker compose down`.
- Kubernetes Pods also survive spawner shutdown. Operators remove stopped Pods
  after verifying the saved namespace/name/UID and spawn ownership labels.
- Keep controller execution records while children exist. If launch status is
  uncertain, inspect the process or container before requesting a replacement.
  A new task creates a new instance; retrying does not restart a stopped one.

## Development

From the repository root:

```sh
go test -race -count=1 -timeout=3m ./apps/agents/spawner/...
go vet ./apps/agents/spawner/...
```

Focused tests use local fixtures. See [API/MCP tests](../../../framework/tests/README.md#mcp-api-tests)
for service-backed scenarios and [AGENTS.md](AGENTS.md) for implementation contracts.

Explore [11 practical Commander use cases](https://github.com/defos-ai/commander/blob/main/docs/use-cases.md):
security operations, authorized security testing, compliance monitoring,
multi-agent development, incident response, prospect research and outreach,
competitive intelligence, data processing, ticket resolution, infrastructure
monitoring and long-running research for universities and R&D centers.
