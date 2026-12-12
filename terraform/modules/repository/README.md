# Module `repository`

Manages one GitHub repository from its effective YAML object
(module defaults ← `defaults.yaml` ← `repos/<repo>.yaml`, merged by
`terraform/root/repo`).

```hcl
module "repository" {
  source     = "../../modules/repository"
  name       = "demo"
  owner_kind = "org" # user | org
  config     = local.effective # shape of repos/<repo>.yaml
}
```

| Address | What |
|---|---|
| `github_repository.this` | the repository; `archive_on_destroy = true`, never deleted |
| `github_branch_default.this[0]` | the default branch (`config.default_branch`, default `main`) |
| `github_repository_ruleset.this["<name>"]` | `rulesets` |
| `github_branch_protection.this["<pattern>"]` | `branch_protections` (classic; adoption only) |
| `github_repository_collaborators.this[0]` | `access`; absent when `access` is null |
| `github_repository_dependabot_security_updates.this[0]` | `security.dependabot_security_updates`; absent while `keep_security_updates` is false and `security.vulnerability_alerts` and `security.dependabot_security_updates` are both false. The repo root sets `keep_security_updates` false for a repository the plan creates and for a live one whose state holds the repository but not this resource (created that way), so it stays unmanaged with no follow-up import: creating it with `enabled = false` sends `DELETE .../automated-security-fixes`, reported to fail with 422 while alerts are off. Turning both off on an existing repository still updates it to `enabled = false`, which sends the same `DELETE` (only the create path is covered) |
| `github_actions_repository_permissions.this[0]` | `actions.enabled`, `actions.allowed`, `actions.selected` |
| `github_workflow_repository_permissions.this[0]` | `actions.default_token`, `actions.can_approve_prs` |
| `github_repository_deploy_key.this["<title>"]` | `deploy_keys` |
| `github_actions_variable.this["<name>"]` | `variables` |
| `github_repository_environment.this["<name>"]` | `environments` |
| `github_repository_environment_deployment_policy.this["<env>/<pattern>"]` | `environment_branch_patterns` |
| `github_issue_labels.this[0]` | `labels` (authoritative); absent when `labels` is null |
| `github_repository_vulnerability_alerts.this[0]` | `security.vulnerability_alerts`; absent when `archived` |
| `github_repository_pages.this[0]` | `pages`; absent when `pages` is null |
| `github_repository_custom_property.this["<name>"]` | `custom_properties` (orgs only); `property_type` from `var.custom_property_types`, the repo root's map of `org/custom-properties.yaml` names to `value_type` |

Outputs: `repo_id` (number), `node_id`, `name`, `archived` (bool),
`dependabot_security_updates_managed` (bool), `custom_property_names`
(name to `property_type`).

`custom_properties` takes, per property, a list of strings (the repo root
turns a single value into a one-element list). Validations refuse it for a
user owner, for a name `var.custom_property_types` lacks, more than one
value for a property that is not `multi_select`, and a `true_false` value
other than `true` or `false`. Values are authoritative: a key removed from
the YAML destroys the instance, which clears the value on GitHub. A value
whose property `org/custom-properties.yaml` no longer defines is forgotten,
not destroyed: the engine moves it to `forgotten` and a `removed` block
drops it from state (`internal/runner/stackroot.go`). Archived repositories
are managed like any other: GitHub accepts property value writes on an
archived repository (verified against the GitHub REST API on 2026-12-05).
A name must be spelled as GitHub has it: GitHub matches names
case-insensitively, but the provider reads a value back by the exact name.

`community` (fork-PR approval, private vulnerability reporting, pull request
creation, code scanning default setup) has no provider 6.13.0 resource and is
not part of `var.config`: the engine's API step (`internal/apistep`) sets it
through the REST API after the apply.

Provider `integrations/github ~> 6.13`; OpenTofu `>= 1.13` (`versions.tf`).
The engine's CI workflows install OpenTofu `1.13.11`, the version in
`.opentofu-version`. The module has no lock file: the roots pin the provider.

## Defaults

Rule: a module default equals GitHub's default for a new repository, with one
exception, `visibility = private`. "REST" is GitHub's OpenAPI description
(`github/rest-api-description`, `descriptions/api.github.com/api.github.com.json`,
read at commit `d560905`, 2026-11-26), request bodies of `POST /user/repos`,
`POST /orgs/{org}/repos` and `PATCH /repos/{owner}/{repo}`. "Provider" is the
`github_repository` schema in provider v6.11.1
(`github/resource_github_repository.go`); rechecked against v6.13.0, the
locked version, where only `web_commit_signoff_required` differs.

| YAML key | Provider attribute | Default | Source |
|---|---|---|---|
| `visibility` | `visibility` | `private` | exception: REST `private` `default: false` (public), and provider `calculateVisibility` falls back to `public` |
| `archived` | `archived` | `false` | REST: repos are created unarchived; provider `Default: false` |
| `is_template` | `is_template` | `false` | REST `default: false` |
| `topics` | `topics` | `[]` | REST: none on create |
| `default_branch` | `github_branch_default.branch` | `main` | GitHub's default branch name for new repos (an owner setting can change it); provider `github_repository` create rejects any other `default_branch` |
| `allow_forking` | `allow_forking` | null (not managed) | REST `PATCH` `default: false`, but the effective value depends on owner policy and visibility, and the provider sends it only for non-public repos. `false` is not sent for a non-public repo when `org_forbids_private_forking` is true (the repo root sets it from `org/org.yaml` `settings.members_can_fork_private_repositories: false`): sending it there was reported to fail with 422 |
| `features.issues` | `has_issues` | `true` | REST `default: true` |
| `features.wiki` | `has_wiki` | `true` | REST `default: true` |
| `features.projects` | `has_projects` | `true` | REST `default: true` |
| `features.discussions` | `has_discussions` | `false` | REST (`POST /user/repos`) `default: false` |
| `merge.merge_commit` | `allow_merge_commit` | `true` | REST `default: true`; provider `Default: true` |
| `merge.squash` | `allow_squash_merge` | `true` | REST `default: true`; provider `Default: true` |
| `merge.rebase` | `allow_rebase_merge` | `true` | REST `default: true`; provider `Default: true` |
| `merge.auto_merge` | `allow_auto_merge` | `false` | REST `default: false`; provider `Default: false` |
| `merge.delete_branch_on_merge` | `delete_branch_on_merge` | `false` | REST `default: false`; provider `Default: false` |
| `merge.update_branch` | `allow_update_branch` | `false` | REST (`PATCH`) `default: false` |
| `merge.squash_title` | `squash_merge_commit_title` | `COMMIT_OR_PR_TITLE` | provider `Default`; REST lists the enum without a default |
| `merge.squash_message` | `squash_merge_commit_message` | `COMMIT_MESSAGES` | provider `Default`; REST lists the enum without a default |
| `merge.merge_title` | `merge_commit_title` | `MERGE_MESSAGE` | provider `Default`; REST lists the enum without a default |
| `merge.merge_message` | `merge_commit_message` | `PR_TITLE` | provider `Default`; REST lists the enum without a default |
| `merge.web_commit_signoff_required` | `web_commit_signoff_required` | `false` | REST (`PATCH`) `default: false`; provider `Default: false` in 6.11.1, Optional+Computed without Default in 6.13.0 |
| `security.vulnerability_alerts` | `github_repository_vulnerability_alerts.enabled` | `false` | GitHub docs: Dependabot alerts are on for new repos only when the owner opts in ("Automatically enable for new repositories") |
| `security.dependabot_security_updates` | `github_repository_dependabot_security_updates.enabled` | `false` | same opt-in as above |
| `security.secret_scanning` | `security_and_analysis.secret_scanning` | null (not managed) | depends on visibility and licence |
| `security.secret_scanning_push_protection` | `security_and_analysis.secret_scanning_push_protection` | null (not managed) | same |
| `actions.enabled` | `github_actions_repository_permissions.enabled` | `true` | GitHub docs: "GitHub Actions is enabled on all repositories and organizations" by default |
| `actions.allowed` | `github_actions_repository_permissions.allowed_actions` | `all` | GitHub docs: enabled Actions may run actions from any public repository |
| `actions.selected` | `github_actions_repository_permissions.allowed_actions_config` | null (no allow-list sent) | only with `allowed: selected`; GitHub has no allow-list until one is set |
| `actions.default_token` | `github_workflow_repository_permissions.default_workflow_permissions` | `read` | GitHub docs: new personal-account repos give `GITHUB_TOKEN` read access; org repos inherit the org setting |
| `actions.can_approve_prs` | `github_workflow_repository_permissions.can_approve_pull_request_reviews` | `false` | GitHub docs: new personal-account repos do not let workflows create or approve PRs; org repos inherit |
| `pages` | `github_repository_pages` | null (not managed) | Pages is off until enabled. null creates no `github_repository_pages`, so a live site is left alone; `export` writes null and reports a live site as unsupported |
| `pages.build_type` | `github_repository_pages.build_type` | `workflow` | REST has no default (enum `legacy`, `workflow`); provider `Default: legacy`. `workflow` is chosen because `legacy` needs `source_branch` |
| `template.include_all_branches` | `template.include_all_branches` | `false` | provider `Default: false` |
| `fork` | `fork = "true"`, `source_owner`, `source_repo` | null (not a fork) | provider: Optional+Computed strings; Read sets `fork = "false"` and empty sources for a non-fork |
| `fork.sync` | (none) | `off` | stored and validated; nothing reads it until the fork-sync command exists |

`auto_init` is set to `true` when neither `template` nor `fork` is given, so
a new repository has a branch for `github_branch_default` to point at. It is
create-only and in `ignore_changes` with `template`.

`fork` is create-only too. The provider (v6.13.0) replaces the repository when
`fork`, `source_owner` or `source_repo` change from a non-empty value
(`ForceNewIfChange(valueChangedButNotEmpty)`), so all three are in
`ignore_changes`: a detached fork (live `fork = "false"`), a renamed parent or
a `fork` removed from the YAML never plans a replace. Without `fork` the module
sends null, never `"false"`. The provider creates a fork asynchronously
(HTTP 202).

## Child resources

Mapping from YAML to the provider (v6.13.0 schema):

- **Rulesets.** The map key is the ruleset name. A ruleset has no GitHub
  default, so the module defaults follow the YAML example: `target: branch`,
  `enforcement: active`, `include: ["~DEFAULT_BRANCH"]`, `exclude: []`.
  `include`/`exclude` become `conditions.ref_name`. `bypass` entries pass
  through verbatim (`mode` becomes `bypass_mode`, which the provider
  requires). `rules.pull_request` becomes the `pull_request` rule
  (`required_approvals` → `required_approving_review_count`, `dismiss_stale` →
  `dismiss_stale_reviews_on_push`, `code_owner_review` →
  `require_code_owner_review`, `last_push_approval` →
  `require_last_push_approval`, `resolve_threads` →
  `required_review_thread_resolution`); `rules.required_checks` becomes
  `required_status_checks` (`strict` → `strict_required_status_checks_policy`,
  each `checks` entry → `required_check`) and needs at least one check. The
  boolean rules `creation`, `update`, `deletion`, `non_fast_forward`,
  `required_linear_history` and `required_signatures` map to the provider
  attributes of the same name; `update_allows_fetch_and_merge` is the
  provider's option of the `update` rule and only matters with `update: true`.
  Unset rules are not sent. Rules the contract has no keys for (merge queue,
  name, message and email patterns, file path, extension, size and path
  length restrictions, Copilot review, required deployments, required code
  scanning), `pull_request.required_reviewers` and
  `required_status_checks.do_not_enforce_on_create` are in `ignore_changes`:
  whatever GitHub has stays (export reports them as unsupported). Export
  leaves out a ruleset whose `required_status_checks` rule has no checks
  (the provider needs at least one), so it stays live and unmanaged.
- **Classic protection.** The map key is the pattern. `repository_id` is the
  repository's node ID: the importer stores the node ID and the attribute is
  ForceNew, so a name would plan a replacement after import.
  `require_conversation_resolution`, `lock_branch`, `force_push_bypassers`,
  `restrict_pushes` and, under `required_pull_request_reviews`,
  `dismissal_restrictions`, `restrict_dismissals` and `pull_request_bypassers`
  are not modeled and are in `ignore_changes`: whatever GitHub has stays
  (export reports them as unsupported).
- **Access.** `access: null` (the default) leaves collaborators unmanaged.
  `access: {}` or empty maps manage an empty set: everyone else is removed.
  Non-empty `teams` is rejected for user owners; team blocks are emitted only
  for orgs. Permissions pass through; the provider says they must be `push` for
  personal repositories.
- **Dependabot security updates and Actions** are always managed (one instance
  each). `allowed_actions` is passed only when Actions is enabled: the provider
  sends it only then. `actions.selected` (`{github_owned_allowed,
  verified_allowed, patterns_allowed}`, the last two defaulting to `false` and
  `[]`) becomes the `allowed_actions_config` block, sent only when Actions is
  enabled; it is rejected unless `actions.allowed` is `selected`. On import the
  provider's Read loads the allow-list when the repo uses `selected` (v6.13.0
  `resource_github_actions_repository_permissions.go`, Read), so adopting such
  a repo needs `actions.selected`, or the plan removes the allow-list. With
  `selected` and no `actions.selected`, no allow-list is sent.
- **Deploy keys.** The map key is the title. `read_only` unset falls to the
  provider `Default: true`.
- **Environments.** `branch_policy: protected` → `deployment_branch_policy
  { protected_branches = true, custom_branch_policies = false }`; `custom` →
  the reverse; `none` or unset → no block. Each pattern in
  `environment_branch_patterns.<env>` is one
  `github_repository_environment_deployment_policy`, keyed `<env>/<pattern>`.
  Patterns are allowed only for a `custom` environment, and a `custom`
  environment needs at least one. Required reviewers, `prevent_self_review`
  and `can_admins_bypass` are not modeled and are in `ignore_changes`:
  whatever GitHub has stays (export reports them as unsupported).
- **Labels.** One authoritative `github_issue_labels` per repository: a live
  label the map does not declare is deleted at apply. The map key is the
  label name, `color` six hex digits without `#`, `description` optional.
  v6.13.0 compares name, color and description with GitHub's values exactly
  (`resource_github_issue_labels.go`), so the color's case matters. In the
  effective config, `null` (unset) means not managed and `{}` means managed
  and empty; a repo file's `labels: {}` merges by key with `defaults.yaml`
  like any keyed section, so it is empty only when `defaults.yaml` declares
  no labels. Leaving label
  management goes through a root copy without `labels.tf` and with a
  `removed { lifecycle { destroy = false } }` block
  (`internal/runner/stackroot.go`), because deleting the resource deletes
  every label it holds.
- **Dependabot alerts** are one `github_repository_vulnerability_alerts` per
  repository that is not archived (`vulnerability_alerts.tf`). The
  `github_repository.vulnerability_alerts` argument it replaces is deprecated
  in v6.13.0 and Optional+Computed, so the module simply stops setting it. An
  archived repository has no alerts resource: v6.13.0 Create refuses one and
  Read errors on one whose alerts are off. The module alone plans a delete
  (which disables alerts) when a repo is archived; the engine plans that
  archive in a root copy that forgets the resource instead
  (`internal/runner/stackroot.go`), so alerts stay as they are.
- **Pages** are one `github_repository_pages` when `pages` is set
  (`pages.tf`): `build_type`, `cname`, and the `source` block only when
  `source_branch` is set. `source_branch` is refused unless `build_type` is
  `legacy`: v6.13.0 refuses a `source` block for a workflow build, and
  `workflow` is the default. The deprecated `github_repository.pages` block is no
  longer set and is in `ignore_changes`: it is Optional and not Computed, so
  dropping it from a state that holds it would otherwise make Update call
  `DisablePages`. `has_downloads` (deprecated, Optional, not Computed) is in
  `ignore_changes` for the same reason, so a state's value is kept and never
  planned to null. Pages are not gated on `archived`. A `pages` that turns
  null on a managed site is forgotten by the engine, not disabled
  (`internal/runner/stackroot.go`).
- `runner_group` is not used by this module.

Import IDs (provider docs, v6.13.0): repository and default branch `<repo>`;
ruleset `<repo>:<ruleset_id>`; classic
protection `<repo>:<pattern>`; collaborators, Dependabot security updates,
Actions permissions, workflow permissions, issue labels, Dependabot alerts and
Pages `<repo>`; deploy key
`<repo>:<key_id>`; variable `<repo>:<name>`; environment `<repo>:<env>`;
deployment policy `<repo>:<env>:<policy_id>` (a `:` in an environment name is
escaped as `??`); custom property value `<owner>:<repo>:<property>`.

## Archived repositories

What the provider does, verified in v6.11.1 `github/resource_github_repository.go`
(identical in v6.13.0, the newest release `~> 6.11` resolved to on 2026-11-28):

- **Update is skipped.** `resourceGithubRepositoryUpdate` returns early when
  `archived` is true and unchanged (lines 914-917; v6.13.0 lines 925-928). Only
  the change that archives the repo is sent. Unarchiving is not supported.
- **Read skips some attributes.** `resourceGithubRepositoryRead` sets these
  only when the repo is not archived (lines 838-852; v6.13.0 lines 848-862):
  `allow_auto_merge`, `allow_merge_commit`, `allow_rebase_merge`,
  `allow_squash_merge`, `allow_update_branch`, `allow_forking`,
  `delete_branch_on_merge`, `web_commit_signoff_required`, `has_downloads`,
  `merge_commit_message`, `merge_commit_title`, `squash_merge_commit_message`,
  `squash_merge_commit_title`.

For `archived: true` the module **passes null** for all of those it sets
(`local.unread` in `main.tf`, 12 attributes); `has_downloads` is never set.
All other attributes (features, topics, description and so on) are still
read and stay managed. Dependabot alerts are not managed on an archived
repository (no `github_repository_vulnerability_alerts`); the engine forgets
that resource when a repo is archived, it never disables alerts.
The other child resources, Pages included, are not gated on `archived`:
gating them would plan their destruction when a repo is archived.

Passing null does **not** make the plan show null. The provider has an SDK
`Default` for nine of those attributes, and it plans that default for a null
argument:

- `allow_merge_commit` (`true`), `allow_squash_merge` (`true`),
  `allow_rebase_merge` (`true`);
- `allow_auto_merge` (`false`), `delete_branch_on_merge` (`false`);
- `squash_merge_commit_title` (`COMMIT_OR_PR_TITLE`),
  `squash_merge_commit_message` (`COMMIT_MESSAGES`);
- `merge_commit_title` (`MERGE_MESSAGE`), `merge_commit_message` (`PR_TITLE`).

The schema is at v6.11.1 lines 227-286. A real 6.13.0 plan of
`{ archived = true }` showed exactly these values. Against the state of an
archived repo, which the provider never reads these into, they can show as
in-place changes. That is harmless: Update returns early for an archived repo
whose `archived` is unchanged (v6.11.1 lines 914-917; v6.13.0 lines 925-928),
so nothing is sent. The engine's `adopt-clean` classifier treats these
nine attributes on `github_repository.this` as state-only when `archived` is
true both before and after.

**Archiving an active repository plans those defaults too.** Setting
`archived: true` on a repository that is not archived yet nulls the same
attributes in the same update, so that one plan also shows the nine SDK
defaults above for every one whose live value differs (for example
`allow_merge_commit: true` on a repo that had it off). The classifier does
not treat them as state-only there (`archived` is false before), so `plan`
lists them: expect those attributes in the plan that archives a repository.
Whether that update also sends them to GitHub has not been verified.

The other attributes behave differently:

- `allow_update_branch` has no Default, so a null plans as null.
- `allow_forking` is Optional+Computed, so a null keeps the prior state value.
- `web_commit_signoff_required` is Optional+Computed in v6.13.0 and has
  `Default: false` in v6.11.1 (line 290).

The tests in `tests/core.tftest.hcl` assert `local.unread`, i.e. what the module
passes, not what the provider plans. The mock provider applies no SDK defaults.

## Tests

`tests/core.tftest.hcl` and `tests/children.tftest.hcl` use
`mock_provider "github" {}` and `command = plan`, except the
`archiving_keeps_children*` pair, which applies with mocks and then plans the
archive on the same state.
Run `tofu test` with a data dir outside the tree so nothing lands in the
embedded `terraform/`. The tests need no real credentials. The CI `terraform`
job runs `tofu test` here with dummy GitHub App variables
(`.github/workflows/ci.yml`); to run it the same way, from this directory:

```sh
export TF_DATA_DIR=$(mktemp -d)
export GITHUB_APP_ID=1 GITHUB_APP_INSTALLATION_ID=1 GITHUB_APP_PEM_FILE=dummy
tofu init -backend=false && tofu test
rm -f .terraform.lock.hcl
```
