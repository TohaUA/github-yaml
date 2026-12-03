---
name: changing-github-yaml-engine-workflows
description: Changes the reusable workflows of the github-yaml engine (.github/workflows/ghyaml-*.yml) that config repositories call, and keeps their guard tests, action pins and generated reference page in step. Use when asked to edit, fix or extend ghyaml-plan-apply, ghyaml-adopt or ghyaml-rotate, bump an action pin in them, or change their inputs, secrets or outputs.
allowed-tools:
  - Read
  - Grep
  - Glob
  - Bash(git status *)
  - Bash(git diff *)
  - Bash(git log *)
  - Bash(git show *)
---

# Changing github-yaml engine workflows

This skill changes an engine workflow and proves the change against the
workflow guard tests and the contract config repositories depend on.

## Steps

1. Read [For engine maintainers](../../../docs/ci.md#for-engine-maintainers)
   and the workflow [invariants](../../../AGENTS.md#invariants). They own the
   rules a workflow keeps.
2. Read the `TestEngine_*` tests in
   [engine_workflow_test.go](../../../internal/scaffold/engine_workflow_test.go)
   that cover the steps you change. A failing one is a broken rule, not a
   test to loosen.
3. A change to the inputs, secrets or outputs of a workflow changes what
   every config repository calls, and `TestEngine_WorkflowCallContract`
   fails on it. Weigh it against the
   [release promises](../../../docs/upgrading.md#release-promises) first.
4. Run `go generate ./...` to refresh the
   [CI workflows reference](../../../docs/reference/ci-workflows.md), then
   the [checks](../../../AGENTS.md#checks), `actionlint` included.
5. Stop with the change uncommitted.

## Never

<!-- BEGIN GEN:never -->
- Create, move or delete a `v*` tag. Releases are the owner's.
- Push a branch or merge a pull request.
- Commit owner data: a real login, organization, runner name, host, endpoint, path or secret. Use the synthetic values the fixtures use.
- Edit `compat/<v>/` by hand. It changes only through `go test ./internal -run TestCompat -update`, reviewed as data.
- Change `ENGINE_VERSION` in `.github/workflows/ghyaml-*.yml` outside a release.
- Run a test with `-update` or `-docgen` to turn it green without reading the diff it writes.
<!-- END GEN -->
