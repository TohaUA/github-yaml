# How github-yaml works

How the CLI runs OpenTofu, and why it never deletes a repository.

## Running OpenTofu

`plan`, `apply`, `refresh`, `plan-all`, `apply-all`, `rename`, `forget`,
`untaint`, `state push`, `rekey` and `watch-workflows` (when `ci.watch` is not empty)
run inside exactly one `op run --env-file=<env_file> --`
(unless credentials come from the environment, see [1Password](../reference/config-repo.md#1password)): unless `GITHUB_YAML_IN_OP`
is exactly `1`, the CLI re-executes itself with `GITHUB_YAML_IN_OP=1` (child process with inherited stdio, so it works
the same on every OS), and every `tofu` child inherits that environment.
With `GITHUB_YAML_SOUND=1` it plays `afplay /System/Library/Sounds/Glass.aiff`
first, when `afplay` exists.

The embedded modules and roots, with a `backend.tf` for the state mode
(`local` for git, `s3` for s3), are extracted to
`$XDG_CACHE_HOME/github-yaml/<version>-<mode>/`
(`~/.cache` when unset); a `(devel)` or `+dirty` build re-extracts on
every run. Each
extraction is written to a temporary directory beside the target and renamed
into place, so concurrent runs never see or remove a half-written tree. The
extraction also writes each root's import blocks, embedded as
`terraform/root/<kind>/imports.blocks.hcl`, into the root as
`imports_blocks.tf`: `tofu test` crashes on a root that contains an import
block ([opentofu/opentofu#4776](https://github.com/opentofu/opentofu/issues/4776)),
so the embedded roots hold none. The CLI fails early when `tofu version` does
not satisfy the roots' `required_version`.

Each stack gets its own `TF_DATA_DIR` (`.terraform-data/repos/<repo>` or
`.terraform-data/org`); all stacks share `TF_PLUGIN_CACHE_DIR`
(`$XDG_CACHE_HOME/github-yaml/plugins`). The environment of every `tofu`
child is also cleaned (OpenTofu reads the same `TF_*` names):

- `GITHUB_OWNER` and `GITHUB_ORGANIZATION` are removed (provider 6.13 prefers
  them over `owner`);
- for an organization (its org stack and its repo stacks) `GITHUB_TOKEN` and
  `GH_TOKEN` are removed and `GH_PATH=/nonexistent` is set, so only the org's
  GitHub App can authenticate;
- for a user, `GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID` and
  `GITHUB_APP_PEM_FILE` are removed (provider 6.13 reads them even without
  `app_auth`);
- `TF_CLI_ARGS`, every `TF_CLI_ARGS_<command>` and `TF_WORKSPACE` are
  removed, so nothing adds flags to or retargets the engine's commands;
- `GITHUB_LEGACY_CLIENT` is removed (the roots pin `legacy_client = true`),
  and `TF_LOG`, `TF_LOG_CORE`, `TF_LOG_PATH` and `TF_LOG_PROVIDER` are
  replaced by `TF_LOG_PROVIDER=WARN`, so the provider's own rate-limit waits
  reach stderr (see [Limits](../reference/limits.md)).

`tofu version` runs with none of those credentials or overrides.

## Repositories are archived, never deleted

github-yaml never deletes a repository, and never applies a plan that
would:

- The repository module sets `archive_on_destroy = true` on every
  repository, archived or not, fork or not. Provider 6.13.0 makes the
  argument optional; unset, its default is `false`, and a destroy deletes
  the repository. Set, a destroy archives it instead.
- A plan that deletes or replaces a repository fails its stack, so neither
  `apply` nor CI applies it, under `ci.unsafe` `hold` and `auto`
  ([Plan classification](../reference/planning.md#plan-classification-adopt-clean)).
- With `state.mode: git`, deleting `repos/<name>.yaml` fails the next plan:
  `repos/<name>: state exists but repos/<name>.yaml is gone; restore the
  file, then: …` ([State moves](../reference/state.md#state-moves)).
- To retire a repository, set `archived: true` and keep its file. A
  repository that left the owner is dropped with `forget`.

Deleting or transferring a repository is a manual owner action on GitHub,
and github-yaml cannot prevent it there. In an organization, a member with
admin access to a repository can delete or transfer it while "Allow members
to delete or transfer repositories for this organization" is on (Settings,
Member privileges); turned off, only organization owners can
([Setting permissions for deleting or transferring repositories](https://docs.github.com/en/organizations/managing-organization-settings/setting-permissions-for-deleting-or-transferring-repositories)).
github-yaml does not manage that setting: `github_organization_settings`
in provider 6.13.0 has no argument for it, and the REST API shows it as
`members_can_delete_repositories` in the organization object while
`PATCH /orgs/{org}` takes no parameter for it.
