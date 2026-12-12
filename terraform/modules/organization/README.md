# Module `organization`

Manages one GitHub organization from
`org/{org,members,teams,runner-groups,custom-properties,rulesets}.yaml`,
loaded by `terraform/root/org`.

```hcl
module "organization" {
  source = "../../modules/organization"

  billing_email               = var.billing_email   # TF_VAR_billing_email
  protected_admins            = ["admin1"]          # org.yaml protected_admins
  settings                    = { name = "Acme" }   # org.yaml settings
  actions                     = { allowed_actions = "all" }
  members                     = { admin1 = "admin", user2 = "member" }
  teams                       = { core = { name = "Core", members = { admin1 = "maintainer" } } }
  runner_groups               = { ci = { visibility = "selected" } }
  runner_group_repository_ids = { ci = [101] }      # the root derives this from repos/*.yaml
  custom_properties           = { tier = { value_type = "single_select", allowed_values = ["prod", "internal"] } }
  rulesets                    = { prod = { repositories = { properties = { include = [{ name = "tier", values = ["prod"] }] } }, rules = { deletion = true } } }
  oidc                        = { subject_claims = ["repo", "repo_property_tier"] }
}
```

| Address | What | Import ID (provider v6.13.0) |
|---|---|---|
| `github_organization_settings.this` | `settings` + `billing_email`; `prevent_destroy = true` | organization ID (numeric) |
| `github_membership.this["<login>"]` | `members`; `role`, `downgrade_on_destroy = false` | `<org>:<login>` |
| `github_team.this["<slug>"]` | `teams` | team ID or team slug |
| `github_team_members.this["<slug>"]` | `teams.<slug>.members`, only for teams that list members | team slug or team ID |
| `github_actions_runner_group.this["<name>"]` | `runner_groups` | runner group ID (numeric) |
| `github_actions_organization_permissions.this` | `actions` | organization name |
| `github_organization_custom_properties.this["<name>"]` | `custom_properties` | property name |
| `github_organization_ruleset.this["<name>"]` | `rulesets` (branch and tag targets) | ruleset ID (numeric) |
| `github_actions_organization_oidc_subject_claim_customization_template.this[0]` | `oidc.subject_claims`, only when set | organization name |
| `terraform_data.guard` | plan-time preconditions (below) | none |

Outputs: `membership_ids`, `team_ids`, `runner_group_ids` (maps by key),
`custom_property_names` and `ruleset_names` (sorted lists), and
`oidc_subject_claims` (the template's claim keys, null without one).

Provider `integrations/github ~> 6.11`; OpenTofu `>= 1.13` (`versions.tf`).
The engine's CI workflows install OpenTofu `1.13.11`, the version in
`.opentofu-version`. The module has no lock file: `terraform/root/org` pins
the provider.

## Guard

`terraform_data.guard` fails the plan, and nothing else is planned, when:

- two `members` logins differ only in case;
- two members of one team differ only in case;
- a login in `protected_admins` is missing from `members`;
- a login in `protected_admins` has role `member`;
- `runner_groups` names the built-in `Default` group (any case);
- two `teams` slugs differ only in case;
- two `runner_groups` names differ only in case;
- two `custom_properties` names differ only in case.

Removing a login that is not protected is allowed and removes the user from
the organization (see Members).

GitHub logins are case-insensitive, so every login comparison uses `lower()`.
A protected `Admin1` matches `admin1` in `members.yaml`. Without the duplicate
check, `Admin1: admin` and `admin1: member` would be two memberships of one
user, and deleting one of them would call `RemoveOrgMembership` for that user.
`terraform/root/org` also matches the import map (`var.imports_file`, which
`github-yaml plan` resolves) for `memberships`, `team_members`, `teams` and
`runner_groups` case-insensitively, and re-keys each entry to the configured
key; the slug and name checks above keep that re-keying unambiguous.

Instances stay keyed by the YAML spelling, so existing state addresses do
not move. A key whose spelling changes in case alone (`user2` to `User2`)
is therefore a new address: the plan deletes the old instance (revoking the
membership, deleting the team) and creates or imports the new one.
`github-yaml plan` fails such a plan (`caseOnlyRekeys`,
`internal/runner/gates.go`); keep the spelling the state has.

## Settings

`settings` holds every argument of `github_organization_settings` except
`billing_email`, with the provider's names (`schema/org.schema.json`
`$defs.settings`; `internal/schema_test.go` fails when a provider bump adds or
removes one). An absent key is sent as null, so the provider default applies.
That default may differ from the live value and show as drift, so
`github-yaml export` writes every key GitHub returns. When GitHub does not
return a setting whose provider default is `true` or `read`
(`has_*_projects`, `default_repository_permission`, `members_can_create_*`
except internal repositories), export fails instead of leaving the key out:
Read stores `false` or `""` for it, and the plan would apply the default
over a value the token cannot see. Other missing settings are reported in
`unsupported.txt`; their default is the value Read stores, so no change is
planned.

`prevent_destroy`: the provider's delete removes nothing. It PATCHes the
organization with `billing_email = "email@example.com"`
(`resource_github_organization_settings.go:519-554`).

### `billing_email`

The value comes from `TF_VAR_billing_email`, so it never sits in the config
repo. Whether the org's App installation token can read `billing_email` back
is not yet verified against a live org (checked at the first org adoption).
If it cannot, every plan would show `billing_email` as a change. The fallback then is
`lifecycle { ignore_changes = [billing_email] }` on
`github_organization_settings.this`, documented here. With that, the
configured value is sent only on create. After that, OpenTofu plans the value
from state, and the provider sends whatever non-empty value that is
(`buildOrganizationSettings` always includes a set `billing_email`).

## Members

There is one map keyed by login, with `role` as an attribute. A role change is
an in-place update. Split admin and member maps would turn it into a removal
followed by a re-invite. `role` is not ForceNew; `username` is
(`resource_github_membership.go:29,33-39`).

Members are authoritative, so `downgrade_on_destroy = false`. Removing a login
from `members.yaml` destroys its instance, and the provider's delete calls
`RemoveOrgMembership` (`resource_github_membership.go:191-196`). With `true`,
the delete would never remove anyone (`:153-190`): it downgrades an admin to
member and leaves a member as is. The flag would have helped only if a role
change meant remove plus re-invite, and one instance per login already makes
that an in-place update. Protected admins cannot be removed or demoted:
`terraform_data.guard` fails the plan first.

The engine's state-only allowlist entry `downgrade_on_destroy` (adopt-clean)
now covers only the import-time default. An import does not read the flag
back (the provider's Read never sets it), so the first plan after an import
can show it being set to `false`. Nothing is sent to GitHub for it.

## Teams

- `parent` is the parent's slug. `parent_team_id` accepts an ID or a slug
  (`util_team.go` `getTeamID`), which avoids a self-reference inside the
  `for_each`. A new nested team under a new parent can fail on the first apply,
  because the instances are created in parallel and the parent may not exist
  yet. Apply again.
- `privacy` defaults to `secret`, or to `closed` when `parent` is set. GitHub
  allows only closed nested teams.
- `notification_setting` is `notifications_enabled` (the default, the same as
  the provider's `Default`) or `notifications_disabled`. The provider's Read
  sets the live value (`resource_github_team.go:50-56,272`), so an imported
  team with notifications off must say so, or the plan turns them back on.
- `github_team_members` is authoritative for its team. Its `members` is a
  Required set block, so a team without members has no instance. Removing a
  team's last member destroys the instance, and its delete removes every member
  (`resource_github_team_members.go:220-239`).

## Runner groups

- `selected_repository_ids` is sent only for `visibility: selected`, because the
  provider rejects it otherwise. The IDs come from `runner_group_repository_ids`.
  The root builds it from each non-archived repo's effective `runner_group`.
  That is the repo file's own key, or `defaults.yaml`'s when the repo file has
  none. An explicit `runner_group: null` opts out, and archived repos ignore
  defaults.
- **The built-in `Default` group is not managed.** The provider has no handling
  for it in v6.13.0 (`resource_github_actions_runner_group.go`):
  - Create posts a new group with that name, which collides with the existing
    group.
  - Import is a plain ID passthrough, so it would read the group.
  - Every update also calls `SetRepositoryAccessRunnerGroup`.
  - Delete always calls `DeleteOrganizationRunnerGroup`, so removing the entry
    from YAML would try to delete the org's Default group.

  The schema (`propertyNames`) and the guard therefore reject the name.

## Custom properties

- One `github_organization_custom_properties` per organization-level
  definition. Create and update are the same PUT.
- `value_type` cannot change: GitHub answers a PUT with another type with
  422 `Unable to save '<name>'. Value type cannot be changed.`, with and
  without repository values (verified against the GitHub REST API on
  2026-12-05). The provider does not mark it ForceNew
  (`resource_github_organization_custom_properties.go`), so the module
  alone would plan an in-place update that fails at apply. The engine
  passes `-replace` for each definition whose YAML type differs from the
  live one: the delete clears the property's values on every repository,
  until the repo stacks set them again. A `replace_triggered_by` on a
  helper resource is not used: creating the helper counts as a change, so
  every definition being imported (adoption) would be replaced too.
- Every argument but one is set, so the YAML is the whole definition and
  an exported file plans no change: `allowed_values` is `[]` for the
  non-select types, and `default_value` and `description` are `""` when
  unset (Create sends `""` and Read stores `""` for a missing value).
  `values_editable_by` is null when unset: nothing is sent, and the
  provider (Optional+Computed) keeps GitHub's value. GitHub always reports
  it, `org_actors` for a definition created without it (verified against
  the GitHub REST API on 2026-12-05), and export writes it; null is kept,
  as it is harmless.
- The variable's validations repeat `schema/custom-properties.schema.json`
  (value types, `allowed_values` for the select types only, `default_value`
  when `required` and only then, no `default_value` and no `required: true`
  for `true_false` and `multi_select`) and add one the schema cannot
  express: a select default must be one of `allowed_values`. GitHub refuses
  a default on a definition that is not required (422 `Validation failed:
  Default value must be empty`, verified against the GitHub REST API on
  2026-12-05).
- Names: GitHub matches them case-insensitively (verified against the
  GitHub REST API on 2026-12-05). Two names that differ only in case fail
  `terraform_data.guard`; the engine refuses a name that differs from the
  live one only in case, since repository values must be spelled as GitHub
  has the name.
- `true_false` and `multi_select` take no `default_value` (and so cannot be
  `required`, which GitHub ties to a default): Read sets `default_value`
  from go-github's `CustomProperty.DefaultValueString`, which returns `""`
  for every type but `string`, `single_select` and `url`, so such a
  default would plan an update on every run. A `true_false` with a default
  is a `single_select` with `allowed_values = ["true", "false"]`. Lift the
  two validations once the provider reads these defaults back.
- Removing a definition deletes it on GitHub, which clears its values on
  every repository (verified against the GitHub REST API on 2026-12-05;
  a later write of a value for it is refused with 422 `Unexpected property
  '<name>'`).
- The provider has no `regex` or `require_explicit_values` arguments. The
  PUT it sends on create and update omits them; whether GitHub then keeps
  or clears a live value is not verified live. Export reports a definition
  that has either in `unsupported.txt`.

## Rulesets

- One `github_organization_ruleset` per `rulesets` entry, `branch` or `tag`
  target only; push rulesets are not managed. The body mirrors the
  repository module's `rulesets.tf`, with the same keys and defaults
  (target `branch`, enforcement `active`, include `["~DEFAULT_BRANCH"]`,
  exclude `[]`, no bypass actors) and the org resource's rule set: there is
  no `update_allows_fetch_and_merge`, merge queue or required deployments
  rule in provider v6.13.0's `github_organization_ruleset` (the engine
  never imports a live ruleset that has one: an update would delete it).
- `repositories` takes exactly one of `properties` or `names` (a
  validation). `properties` becomes a `repository_property` condition, its
  `include` and `exclude` lists (`{name, values}`) in the order written,
  `source = "custom"`; `exclude` is `[]` when unset, and a property listed
  twice in one list is refused (a validation). `names` becomes a `repository_name` condition with `exclude`
  `[]` and `protected` `false` when unset, what the provider reads back for
  a condition that never set them. Repository-ID conditions are not
  modeled.
- A property condition's name is sent as written. GitHub matches it
  exactly (verified against the GitHub REST API on 2026-12-05: a condition
  naming `PROJECT` for a property defined as `project` returned 422
  `Invalid property 'PROJECT' with source 'custom'`), and `validate`
  refuses a name spelled otherwise than in `org/custom-properties.yaml`.
  GitHub returned `property_values` in the order sent and the `include`
  conditions as sent (verified against the GitHub REST API on 2026-12-05),
  and export writes GitHub's order, so adoption plans no reorder.
- The ruleset depends on `github_organization_custom_properties.this`, so
  a property created in the same apply exists before a condition names it.
- An actor without an ID (`OrganizationAdmin`) is sent with `actor_id`
  null; the provider sends no ID and reads it back as `0`, which its
  `bypass_actors` diff treats as unchanged.
- Rule blocks the contract has no keys for (pattern and file rules, code
  scanning, Copilot review, required workflows, required reviewers,
  `do_not_enforce_on_create`) are in `lifecycle.ignore_changes`: kept as
  GitHub has them. Export reports each live one.
- GitHub requires org ruleset names to be unique ignoring case (verified
  against the GitHub REST API on 2026-12-05: creating `GHYAML-PROBE` next
  to `ghyaml-probe` returned 422 `Name must be unique`).
  `terraform_data.guard` fails on two `rulesets` names that differ only in
  case; the engine refuses a name that differs from a live one only in
  case before the org root runs.

## Actions

- `enabled_repositories` is `all` (the default), `none` or `selected`. The
  repository list of `selected` is not modeled: `enabled_repositories_config`
  is in `ignore_changes`, so the list stays as GitHub has it (Read fills it
  and the update sends it back). Switching to `selected` is done on GitHub:
  from another value there is no list in state, and the provider's update
  first sets `selected` on GitHub, then fails asking for
  `enabled_repositories_config`, leaving the org on `selected` with whatever
  list GitHub holds (maybe none). The engine therefore fails an org plan
  that switches to `selected`, or that changes the setting while it is on
  `selected` with no repositories: switching org Actions to selected
  repositories is not supported from YAML; set it in GitHub, then
  re-export. An org already on `selected` with repositories plans as usual.
- `allowed_actions` is `all` (the default), `local_only` or `selected`. With
  `enabled_repositories: none` the module passes null: GitHub returns no
  `allowed_actions` then and Read stores `""`, so `all` would plan a change
  on every run. Switching an org to enabled_repositories none sends an
  empty allowed_actions; not yet checked against the live API.
- `selected` (`github_owned_allowed`, `verified_allowed`, `patterns_allowed`)
  maps to `allowed_actions_config`. It is allowed only with
  `allowed_actions: selected`, and `allowed_actions: selected` requires it.
  Read fills `allowed_actions_config` from the live org, so leaving it out
  would plan it away.
- `sha_pinning_required` is Optional+Computed and is not managed.

## OIDC

- `oidc.subject_claims` is the organization's Actions OIDC subject claim
  template, in order:
  `github_actions_organization_oidc_subject_claim_customization_template`
  with `include_claim_keys`, created only when the list is set (null: no
  resource, the template stays as GitHub has it). The module refuses an
  empty list (the provider requires at least one key), a key with a
  character other than a letter, digit or underscore (GitHub's REST
  description: "Each claim key can only contain alphanumeric characters
  and underscores") and a key listed twice.
- The provider's delete does not remove the template: it sets it to
  `repo, context`. The engine never plans it: when `org.yaml` drops
  `oidc.subject_claims`, the org stack plans in a copy of the root whose
  module has no `oidc.tf` (and no `oidc_subject_claims` output) and
  forgets the resource with a `removed` block (`destroy = false`). GitHub answers 404 when an organization has no custom
  template (verified against the GitHub REST API on 2026-12-05); the
  provider's Read turns that 404 into an error, so a template removed on
  GitHub fails the next refresh until the resource is forgotten (not
  verified live).
- `use_immutable_subject` is not managed: provider v6.13.0 does not send
  it, and what its `PUT` does to the setting is not verified.
- The OIDC custom property inclusion list (`oidc.custom_properties` in
  `org/org.yaml`) has no resource in provider v6.13.0; the engine's API
  step manages it outside this module.

No `github_app_installation_repositories`: it needs a user token, and org
stacks authenticate only as the org's App.

## Tests

`tofu test` (mock provider), with TF_DATA_DIR outside the tree. Mock
providers do not apply SDK schema defaults, so the tests check that the
module leaves an absent value as null. They do not check the provider's
default.

They need no real credentials. The CI `terraform` job runs `tofu test` here with dummy GitHub App variables
(`.github/workflows/ci.yml`); to run it the same way, from this directory:

```sh
export TF_DATA_DIR=$(mktemp -d)
export GITHUB_APP_ID=1 GITHUB_APP_INSTALLATION_ID=1 GITHUB_APP_PEM_FILE=dummy
tofu init -backend=false && tofu test
rm -f .terraform.lock.hcl errored_test.tfstate
```

Teardown cannot destroy a `prevent_destroy` resource, so a passing run can
leave `errored_test.tfstate` here; delete it, as CI does.
