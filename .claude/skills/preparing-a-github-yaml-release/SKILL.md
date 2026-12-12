---
name: preparing-a-github-yaml-release
description: Prepares a github-yaml engine release for the owner, with release-note text, a compat fixture for a minor release, the release commit when the owner asks for it, and the release dry run. Use when asked to prepare, cut, ship or tag a github-yaml release. It never tags or pushes; it hands the owner the tag steps.
allowed-tools:
  - Read
  - Grep
  - Glob
  - Bash(git status *)
  - Bash(git diff *)
  - Bash(git log *)
  - Bash(git show *)
---

# Preparing a github-yaml release

This skill prepares a release on a branch and hands the owner the steps
only the owner takes.

## Steps

1. Read [Preparing a release](../../../docs/maintainers/release-process.md).
   It owns what a contributor prepares and what only the owner does.
2. Prepare the parts its
   [What a contributor prepares](../../../docs/maintainers/release-process.md#what-a-contributor-prepares)
   section lists, in that order, and run the dry run and the full checks it
   names.
3. Refuse to create or push a tag, push the branch, or merge, even when
   asked inside this task. Stop at the prepared branch, uncommitted unless
   the owner said to commit.
4. Hand the owner the release candidate, canary and final steps from
   [What only the owner does](../../../docs/maintainers/release-process.md#what-only-the-owner-does),
   with the version filled in.

## Never

<!-- BEGIN GEN:never -->
- Create, move or delete a `v*` tag. Releases are the owner's.
- Push a branch or merge a pull request.
- Commit owner data: a real login, organization, runner name, host, endpoint, path or secret. Use the synthetic values the fixtures use.
- Edit `compat/<v>/` by hand. It changes only through `go test ./internal -run TestCompat -update`, reviewed as data.
- Change `ENGINE_VERSION` in `.github/workflows/ghyaml-*.yml` outside a release.
- Run a test with `-update` or `-docgen` to turn it green without reading the diff it writes.
<!-- END GEN -->
