# Adding a repository setting

This page lists, in order, the files a new key of `repos/<repo>.yaml` and
`defaults.yaml` touches. The list follows the existing key
`merge.update_branch` (`git grep -l update_branch`) and the commit that
added `labels` (`2195db5`, "feat: manage issue and PR labels"). Each step
names the test that fails when the step is skipped. Where no test fails, the
step says so, and the review has to catch the gap.

Read [Compatibility](../../CONTRIBUTING.md#compatibility) and the
[release promises](../upgrading.md#release-promises) first: existing YAML
stays valid, existing configs keep planning `No changes.`, and a new key
defaults to "not managed" or the GitHub default.

## Steps

1. **`schema/repo.schema.json`.** Add the key with a `description`: what it
   manages on GitHub, and what happens when the key is absent.
   Fails if skipped: `TestRepoSchemaMatchesModuleConfig` (the schema and the
   module's `var.config` must have the same paths) and
   `TestSchema_EveryKeyDescribed` (every key has a description).

2. **`terraform/modules/repository/variables.tf` and `main.tf`.** Add the
   key to `var.config` as `optional(<type>, <default>)` and pass it to the
   provider argument in `main.tf` (or in the module file that holds the
   resource). For an archived repository the module passes `null` for the
   settings GitHub does not read back (`local.unread` in `main.tf`). The
   default follows the
   module README's [Defaults](../../terraform/modules/repository/README.md#defaults)
   rule; a key whose default would change what an existing config plans
   defaults to `null` (not managed) instead (step 10).
   A new top-level section is also listed in `terraform/root/repo/load.tf`
   (`object_sections` or `keyed_sections`) and in the Go copy of those lists
   in `internal/repofile/repofile.go`. No test compares the two lists.
   Fails if skipped: `TestRepoSchemaMatchesModuleConfig`, for
   `variables.tf`. No Go test notices a key that `main.tf` never passes on:
   the argument stays in `left` (step 3), and only a `tofu test` case
   (step 4) shows it.

3. **`internal/coverage_test.go`.** `moduleResources` lists every resource
   of the modules with the arguments the module deliberately leaves to the
   provider (`left`). If the new key sets an argument that `left` lists,
   remove it from `left`; for a new resource type, add an entry.
   Fails if skipped: `TestModuleArgumentsSetOrIgnored` reports a `left`
   entry the module now sets. A new resource type without an entry is not
   checked at all, and no test notices the missing entry.

4. **The module `tests/*.tftest.hcl`.** Add `run` blocks for the default and
   for a set value, as `tests/core.tftest.hcl` does for `update_branch`
   (default `false`, and `null` on an archived repository). The CI
   `terraform` job runs `tofu test` in every module and root directory; see
   the module README's [Tests](../../terraform/modules/repository/README.md#tests)
   section for the local command and environment.
   Fails if skipped: nothing. No test requires a new key to have a
   `tofu test` case.

5. **The module README row.** Add the key to the
   [Defaults](../../terraform/modules/repository/README.md#defaults) table:
   YAML key, provider argument, module default, and the source of that
   default.
   Fails if skipped: nothing. No test reads the table.

6. **`internal/export` and its goldens.** Make `internal/export/repo.go`
   write the key from what GitHub returns, so that an exported config plans
   no change. Regenerate the goldens with `go test ./internal/export -update`
   and review the diff as data.
   Fails if skipped: nothing notices a key that export leaves out. Once
   export writes it, `TestExportRepo_*` compare the goldens,
   `TestExportOutputPassesValidate` validates every string export writes,
   and `TestExportGoldensSeamTerraform` plans every golden with the real
   root (it skips without `tofu`).

7. **`internal/imports` (only for a new resource).** A resource that exists
   on GitHub before the config manages it needs an import ID from
   `internal/imports`, an import block in
   `terraform/root/repo/imports.blocks.hcl`, and its key in the locals of
   `terraform/root/repo/imports.tf`.
   Fails if skipped: `TestRepo_Goldens` lists the import-map keys across the
   goldens and fails when a new key is not in its list.
   `TestExtract_WritesImportBlocks` fails when a keyed section that the gates
   report has no import block. `TestExportGoldensSeamTerraform` fails when the
   root's `output.import_keys` differs from the map `internal/imports`
   resolves.

8. **`internal/runner/classify.go` and `volatileAttrs`.**
   - `volatileAttrs` (in `internal/runner/digest.go`) lists, per resource
     type, the computed-only attributes the plan digest leaves out. Fails if
     skipped: `TestVolatileAttrsMatchProviderSchema`, for a new resource
     type (it skips without `tofu`).
   - `classify.go` decides which plans are unsafe. A ruleset or branch
     protection key goes into `rulesetStrictness` or
     `branchProtectionStrictness`, as strict, lax, a count or a set. A
     changed key that is not listed there counts as loosening, so the plan
     is classed unsafe even when it tightens. A new argument of
     `github_repository` gets no reason: only `archived` and `visibility`
     are judged there. Delete, replace, forget and `self` apply to every
     resource type; any other change of a new type is judged only if
     `ClassifyStack` or `permissionRaised` names the type.
     Fails if skipped: nothing. Add a `TestClassify_*` case for any change
     here.

9. **`internal/validate/semantic.go`.** A rule that the schema cannot
   express (one key depending on another) goes into `Semantic`, so that a
   file which passes `validate` does not fail at plan.
   Fails if skipped: `TestModuleValidationsHaveCounterparts`, when step 2
   added a `validation` block to `variables.tf`. Each block needs a schema
   rule or a `moduleRuleCases` case, which `TestSemantic_ModuleRules`
   checks.

10. **`TestCompat`.** Run `go test ./internal -run TestCompat -count=1`
    (it skips without `tofu`). Every `compat/<v>/` fixture must still plan
    the values in its `expected.json`; see
    [Proof before release](../upgrading.md#proof-before-release).
    Fails if skipped: `TestCompat` itself, when the new key's default
    changes what an older config plans. A difference here is a behaviour
    change for every config repo on that version: read it, and do not make it
    pass with `-update`.

11. **`examples/`.** Add the key to an example when the docs point to it.
    Fails if skipped: `TestExamplesValidate` fails when an example no
    longer validates. Nothing requires an example to use the new key:
    `TestExamplesShowNewKeys` checks only the keys it names.

12. **`go generate ./...`.** It regenerates the reference pages under
    `docs/reference/` from the schemas and the code. Review the diff like
    code.
    Fails if skipped: `TestDocgen_Current`, which fails when a committed
    page differs from what its source would generate.

13. **The release-note line.** End the commit body with one
    `Release note:` line that tells a config repository owner what the new
    key does and what it defaults to. See
    [Preparing a release](release-process.md) for where release notes go.
    Fails if skipped: nothing.

## Before you push

Run the full checks from [CONTRIBUTING.md](../../CONTRIBUTING.md#checks),
with `tofu` on `PATH`, so that the tests in steps 6, 8 and 10 run instead
of skipping:

```sh
go vet ./...
go test ./...
tofu fmt -check -recursive terraform
```

Use only synthetic values in fixtures, goldens and examples
([No owner-specific data](../../CONTRIBUTING.md#no-owner-specific-data)).
