package fixtures

// ReleaseWorkflow is the template's tag-based Make release shape: one version
// input, a branch resolve job and a tag-only prepare job.
const ReleaseWorkflow = `name: Make release
run-name: Release agent ${{ inputs.version }}
on:
  workflow_dispatch:
    inputs:
      version: {type: string, required: true, default: latest}
jobs:
  resolve:
    if: github.ref_type == 'branch'
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          ref: ${{ github.sha }}
          fetch-depth: 0
      - id: version
        uses: defos-ai/gh-actions/version-tags@v0.1.0
        with:
          command: resolve
          version: ${{ inputs.version }}
      - env:
          VERSION: ${{ steps.version.outputs.version }}
        run: gh workflow run make-release.yml --ref "$VERSION" -f version="$VERSION"
  prepare:
    if: github.ref_type == 'tag'
    runs-on: ubuntu-latest
    steps:
      - name: Verify release tag
        env:
          VERSION: ${{ inputs.version }}
        run: test "$GITHUB_REF" = "refs/tags/$VERSION"
      - uses: actions/checkout@v7
        with:
          ref: ${{ github.sha }}
      - uses: defos-ai/gh-actions/release-version@v0.1.0
        with:
          command: source
          version: ${{ inputs.version }}
  tests:
    needs: prepare
    uses: ./.github/workflows/test.yml
  binaries:
    needs: [prepare, tests]
    uses: ./.github/workflows/build-binaries.yml
  image:
    needs: [tests, binaries]
    uses: ./.github/workflows/push.yml
  publish:
    needs: [prepare, binaries, image]
    runs-on: ubuntu-latest
    steps:
      - run: echo publish fixture
  stable:
    needs: [prepare, image, publish]
    uses: ./.github/workflows/push-stable.yml
`

// LegacyReleaseWorkflow is the retired branch-dispatched shape with
// expected_commit and request_id inputs.
const LegacyReleaseWorkflow = `name: Make release
run-name: Release agent ${{ inputs.version }} ${{ inputs.request_id }}
on:
  workflow_dispatch:
    inputs:
      version: {type: string, required: true}
      expected_commit: {type: string, required: false}
      request_id: {type: string, required: false}
jobs:
  prepare:
    runs-on: ubuntu-latest
    steps:
      - name: Verify requested commit
        env:
          EXPECTED_COMMIT: ${{ inputs.expected_commit }}
        run: |
          if [ -n "$EXPECTED_COMMIT" ]; then
            test "$GITHUB_SHA" = "$EXPECTED_COMMIT"
          fi
  tests:
    needs: prepare
    uses: ./.github/workflows/test.yml
  binaries:
    needs: [prepare, tests]
    uses: ./.github/workflows/build-binaries.yml
  image:
    needs: [tests, binaries]
    uses: ./.github/workflows/push.yml
  publish:
    needs: [prepare, binaries, image]
    runs-on: ubuntu-latest
    steps:
      - run: echo publish fixture
  stable:
    needs: [prepare, image, publish]
    uses: ./.github/workflows/push-stable.yml
`

// BumpWorkflow tags every push to main through the shared action.
const BumpWorkflow = `name: Bump version
on:
  push:
    branches: [main]
permissions:
  contents: write
jobs:
  tag:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6.1.0
        with:
          ref: ${{ github.sha }}
          fetch-depth: 0
      - uses: defos-ai/gh-actions/version-tags@v0.1.0
        with:
          command: push
`
