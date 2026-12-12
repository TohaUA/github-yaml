---
name: adding-a-github-yaml-repository-setting
description: Adds a new key to repos/<repo>.yaml and defaults.yaml in the github-yaml engine, from the schema through the OpenTofu module, export, validation and the compat proof. Use when asked to manage another GitHub repository setting, add a field to schema/repo.schema.json, or expose a provider argument the repository module leaves out.
allowed-tools:
  - Read
  - Grep
  - Glob
  - Bash(git status *)
  - Bash(git diff *)
  - Bash(git log *)
  - Bash(git show *)
---

# Adding a github-yaml repository setting

This skill carries a new repository setting through every file it touches,
in the owner page's order, and runs the test each step answers to.

## Steps

1. Read [Adding a repository setting](../../../docs/maintainers/adding-a-repository-setting.md)
   and the pages it links before the first edit. It owns the ordered file
   list and names the test that fails when a step is skipped; work from it,
   not from memory.
2. Take the steps in its order. After each one, run the test it names and
   expect it to pass before moving on.
3. Keep the [invariants](../../../AGENTS.md#invariants) and finish with the
   [checks](../../../AGENTS.md#checks), after `go generate ./...`.
4. Stop with the change uncommitted, and hand over the release-note line the
   owner page asks for.

## Never

<!-- BEGIN GEN:never -->
- Create, move or delete a `v*` tag. Releases are the owner's.
- Push a branch or merge a pull request.
- Commit owner data: a real login, organization, runner name, host, endpoint, path or secret. Use the synthetic values the fixtures use.
- Edit `compat/<v>/` by hand. It changes only through `go test ./internal -run TestCompat -update`, reviewed as data.
- Change `ENGINE_VERSION` in `.github/workflows/ghyaml-*.yml` outside a release.
- Run a test with `-update` or `-docgen` to turn it green without reading the diff it writes.
<!-- END GEN -->
