# Preparing a release

A release is a tag `vX.Y.Z` on a commit whose engine workflows pin
`ENGINE_VERSION: vX.Y.Z`. Config repositories pin the engine at that
version ([One pin](../upgrading.md#one-pin)), and a published version can
never change, so the owner alone tags and pushes.
A contributor prepares the parts below and hands the owner the rest.

## What a contributor prepares

- **Release-note text.** Each change ends its commit body with one
  `Release note:` line. For the release, that text goes into
  `docs/releases/vX.Y.Z.md` and into a `## vA.B.C to vX.Y.Z` section of
  [docs/upgrading.md](../upgrading.md), which has one for every release so
  far.
  The existing files in `docs/releases/` show the shape.

- **A `compat/<v>/` fixture, for a minor release only.** Patch releases add
  none. The fixture is a synthetic config repo as that release writes it
  (fake owner `example-org`, kind org, no `imports/`). Generate its
  `expected.json` once, then review it as data in the diff:

  ```sh
  go test ./internal -run TestCompat -update
  ```

  The suite and its rules are in
  [Proof before release](../upgrading.md#proof-before-release). `-update`
  rewrites `expected.json` of every fixture, so the diff must touch only
  the new one.

- **The release commit, when the owner asks for it.** Changing
  `ENGINE_VERSION` outside a release is never done; the owner starts the
  release. The release commits so far (`chore: release vX.Y.Z`) change:
  - `ENGINE_VERSION` in every `.github/workflows/ghyaml-*.yml`, including the optional updater;
  - the `$schema` header of every `examples/**/*.yaml`
    (`TestExampleSchemaHeadersMatchEngineVersion` fails until they name the
    new version);
  - the tags in `release_test.go` (`TestCheckReleaseScript` names the
    current version, which must pass the script, and the next patch, which
    must fail it);
  - the new `compat/<v>/`, for a minor release.

- **The dry run**, on the release commit:

  ```sh
  CHECK_RELEASE_SKIP_RC=1 scripts/check-release.sh vX.Y.Z
  ```

  It checks that every `ghyaml-*.yml` has `ENGINE_VERSION` equal to the tag
  without its `-rc.N` suffix, and exits 0 (ok), 1 (a check failed) or 2
  (usage). Before the version bump it fails, by design.
  `CHECK_RELEASE_SKIP_RC=1` skips the second check, which needs the tags
  that only the owner creates.

- **The full checks** from [CONTRIBUTING.md](../../CONTRIBUTING.md#checks),
  with `tofu` on `PATH`, so that `TestCompat` runs instead of skipping. The
  engine workflow pins must still equal `scaffold.Actions`
  ([For engine maintainers](../ci.md#for-engine-maintainers)).

## What only the owner does

Tagging, pushing and merging. A contributor, human or agent, stops at a
prepared branch and hands over these steps:

1. **Release candidate.** Tag the release commit `vX.Y.Z-rc.N` and push the
   tag. The `release-check` workflow runs `scripts/check-release.sh` on
   every pushed `v*` tag. It is a signal, not a gate: the tag is already
   pushed.
2. **Canary.** Pin a config repository to the release candidate (a
   caller's pin may name an `-rc.N` tag) and run it.
3. **Final.** Tag `vX.Y.Z` on the same commit as the candidate that passed
   the canary, and push it. Without `CHECK_RELEASE_SKIP_RC`,
   `scripts/check-release.sh` fails a final tag that no `vX.Y.Z-rc.*` tag
   also marks.
