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

Outputs: `repo_id` (number), `node_id`, `name`, `archived` (bool).

Provider `integrations/github ~> 6.11`; Terraform `>= 1.7`. The module has no
lock file: the roots pin the provider.

## Defaults

Rule: a module default equals GitHub's default for a new repository, with one
exception, `visibility = private`. "REST" is GitHub's OpenAPI description
(`github/rest-api-description`, `descriptions/api.github.com/api.github.com.json`,
read at commit `d560905`, 2026-11-26), request bodies of `POST /user/repos`,
`POST /orgs/{org}/repos` and `PATCH /repos/{owner}/{repo}`. "Provider" is the
`github_repository` schema in provider v6.11.1
(`github/resource_github_repository.go`).

| YAML key | Provider attribute | Default | Source |
|---|---|---|---|
| `visibility` | `visibility` | `private` | exception: REST `private` `default: false` (public), and provider `calculateVisibility` falls back to `public` |
| `archived` | `archived` | `false` | REST: repos are created unarchived; provider `Default: false` |
| `is_template` | `is_template` | `false` | REST `default: false` |
| `topics` | `topics` | `[]` | REST: none on create |
| `default_branch` | `github_branch_default.branch` | `main` | GitHub's default branch name for new repos (an owner setting can change it); provider `github_repository` create rejects any other `default_branch` |
| `allow_forking` | `allow_forking` | null (not managed) | REST `PATCH` `default: false`, but the effective value depends on owner policy and visibility, and the provider sends it only for non-public repos |
| `features.issues` | `has_issues` | `true` | REST `default: true` |
| `features.wiki` | `has_wiki` | `true` | REST `default: true` |
| `features.projects` | `has_projects` | `true` | REST `default: true` |
| `features.discussions` | `has_discussions` | `false` | REST (`POST /user/repos`) `default: false` |
| `features.downloads` | `has_downloads` | `true` | REST `default: true` (attribute deprecated in the provider) |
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
| `merge.web_commit_signoff_required` | `web_commit_signoff_required` | `false` | REST (`PATCH`) `default: false`; provider `Default: false` (6.11.1) |
| `security.vulnerability_alerts` | `vulnerability_alerts` | `false` | GitHub docs: Dependabot alerts are on for new repos only when the owner opts in ("Automatically enable for new repositories") |
| `security.dependabot_security_updates` | (Task 3) | `false` | same opt-in as above |
| `security.secret_scanning` | `security_and_analysis.secret_scanning` | null (not managed) | depends on visibility and licence |
| `security.secret_scanning_push_protection` | `security_and_analysis.secret_scanning_push_protection` | null (not managed) | same |
| `actions.enabled` | (Task 3) | `true` | GitHub docs: "GitHub Actions is enabled on all repositories and organizations" by default |
| `actions.allowed` | (Task 3) | `all` | GitHub docs: enabled Actions may run actions from any public repository |
| `actions.default_token` | (Task 3) | `read` | GitHub docs: new personal-account repos give `GITHUB_TOKEN` read access; org repos inherit the org setting |
| `actions.can_approve_prs` | (Task 3) | `false` | GitHub docs: new personal-account repos do not let workflows create or approve PRs; org repos inherit |
| `pages` | `pages` | null (no Pages) | GitHub: Pages is off until enabled |
| `pages.build_type` | `pages.build_type` | `workflow` | REST has no default (enum `legacy`, `workflow`); provider `Default: legacy`. `workflow` is chosen because `legacy` needs `source_branch` |
| `template.include_all_branches` | `template.include_all_branches` | `false` | provider `Default: false` |

`auto_init` is set to `true` when no `template` is given, so a new repository
has a branch for `github_branch_default` to point at. It is create-only and in
`ignore_changes` with `template`.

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

For `archived: true` the module **passes null** for all of those
(`local.unread` in `main.tf`). All other attributes (features other than
downloads, topics, description and so on) are still read and stay managed.
Child resources are not gated on `archived`: gating them would plan their
destruction when a repo is archived.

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
so nothing is sent. The engine's `adopt-clean` classifier (Task 7) treats these
nine attributes on `github_repository.this` as state-only when `archived` is
true both before and after.

The other attributes behave differently:

- `has_downloads` and `allow_update_branch` have no Default, so a null plans as
  null.
- `allow_forking` is Optional+Computed, so a null keeps the prior state value.
- `web_commit_signoff_required` is Optional+Computed in v6.13.0 and has
  `Default: false` in v6.11.1 (line 290).

The tests in `tests/core.tftest.hcl` assert `local.unread`, i.e. what the module
passes, not what the provider plans. The mock provider applies no SDK defaults.

## Tests

`tests/core.tftest.hcl` uses `mock_provider "github" {}` and `command = plan`.
Run with a data dir outside the tree so nothing lands in the embedded
`terraform/`:

```sh
export TF_DATA_DIR=$(mktemp -d)
terraform init -backend=false && terraform test
rm -f .terraform.lock.hcl
```
