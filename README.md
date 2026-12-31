# github-yaml

[![ci](https://github.com/TohaUA/github-yaml/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/TohaUA/github-yaml/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/TohaUA/github-yaml.svg)](https://pkg.go.dev/github.com/TohaUA/github-yaml)

A CLI that manages GitHub repositories and organisations from YAML files.
It embeds its own Terraform-language (HCL) modules and JSON Schemas and runs
them with OpenTofu, so the CLI, the module code, the provider lock and the
schemas are versioned together.

Your configuration lives in a separate repository of YAML files (your config
repo). That repo contains no `.tf` code; this engine owns all of it.

All guides and reference pages are listed in the
[documentation index](docs/README.md).

Manage Dependabot configuration files and their issue labels through [per-repository ecosystem selections and override files](docs/dependabot.md).

## Prerequisites

- Go 1.27 or later (the engine's `go.mod` says `go 1.27`; `go tool` needs at
  least 1.24).
- OpenTofu (`tofu`) `>= 1.13` on `PATH` (the roots' `required_version`; CI
  and the engine's checks use the version in `.opentofu-version`). The engine
  runs `tofu`, never `terraform`.
- The GitHub CLI `gh` (the scaffolded Taskfile runs `gh auth token`),
  [go-task](https://taskfile.dev) and git.
- The 1Password CLI `op`, or `--secrets env` instead: the commands that run
  OpenTofu then read the credentials below from the environment and never
  run `op` (see [1Password](#1password)).
- Optional: `afplay` (macOS), for `GITHUB_YAML_SOUND=1`.

Besides the tools, a user config repo in git state mode (what `init`
writes) needs:

- A GitHub repository for the config repo, created on GitHub and set as the
  `origin` remote of the local clone; CI runs from it. The state branch
  (`tfstate`) is pushed to it, unless `GITHUB_YAML_STATE_REPO` names another
  repository (required in scope `public`). The state repository must exist
  and be private: the engine refuses a public one, or one the token cannot
  read, before any state is read (see [State in git](#state-in-git)).
- A write PAT: a fine-grained personal access token that `op.env`'s
  `GITHUB_TOKEN` line references; local plans and applies use it. In CI it
  is the environment secret `GHYAML_WRITE_TOKEN`. Its permissions are in
  [CI](#ci).
- For CI, a second, read PAT: the repository secret `GHYAML_READ_TOKEN`,
  which the plan, drift and adopt jobs use.
- A state key, `GITHUB_YAML_STATE_KEY` (locally) and `GHYAML_STATE_KEY` (CI):
  `<key-id>:<passphrase>`, see [Encryption](#encryption).
- For CI from a private config repo, a GitHub plan with environments on
  private repositories. GitHub: "Users with GitHub Free plans can only
  configure environments for public repositories", and "Organizations with
  GitHub Team and users with GitHub Pro can configure environments for
  private repositories"
  ([Managing environments for deployment](https://docs.github.com/en/actions/how-tos/deploy/configure-and-manage-deployments/manage-environments)).
  The engine's CI applies in environment `apply` (an unsafe plan in a
  public repository in environment `apply-review`).

An organization authenticates as its GitHub App instead of a PAT
(`GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID`, `GITHUB_APP_PEM_FILE`); its
CI, in state mode git, plans with a read App and applies with a write App
([docs/ci.md](docs/ci.md#organizations)).

## Quick start

For a GitHub user account whose repositories already exist:

```sh
go run github.com/TohaUA/github-yaml/cmd/github-yaml@latest init \
  --owner <login> --kind user --dir my-github-config
cd my-github-config
task validate
```

Then follow the runbook in the `README.md` that `init` wrote. Fill in
`op.env` (`op://` references only). State mode git finds the config
repository through its `origin` remote, so commit on `main`, create the
repository on GitHub and push it (`init` prints this step too). `task adopt`
then exports every repository into `repos/<repo>.yaml` and plans each one
with `--require adopt-clean`, so every plan only imports; `task apply-all`
then takes them under management.
For an organization use `--kind org` (add `--runner <label>` for CI, see [CI](#ci));
to keep the state in S3, see [Export, init and upgrade](#export-init-and-upgrade).

## Use

Pin the engine as a Go tool in your config repo, then run it from the repo
root:

```sh
go mod init github.com/<owner>/github-config   # only for a repo not made by init
go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@<version>
go tool github-yaml <command>
```

`<version>` is a [release](https://github.com/TohaUA/github-yaml/releases)
tag, or a commit (`@<commit-sha>`) for work not yet tagged.

The operator runbook (adding, renaming and retiring repositories, drift,
"After exit 75", "PAT rotation", "Upgrade the engine", "CI", "State in git",
"Rotate the state key", "Flip a repository's visibility") lives in the
`README.md` that `init` writes into the config repo. The CLI's messages refer to its
sections by name.

## Configuration

Every key of every config file, with its type, default and description: [docs/reference/config/](docs/reference/config/).

Complete, validated config repos for a user and an organization are in
[`examples/`](examples/).

`github-yaml.yaml` at the config repo root (`schema/config.schema.json`):

| Key | Required | Meaning |
|---|---|---|
| `owner` | yes | GitHub user or organization login |
| `kind` | yes | `user` or `org` |
| `state.mode` | no | `git` (encrypted state files on a git branch, see [State in git](#state-in-git)) or `s3`; absent means `s3`, so a v0.1 config repo is unchanged. `init` writes `git` |
| `repos.visibility` | no | `public`, `private` or `all` (default): the repositories this config repo manages, by live visibility (see [Visibility scope](#visibility-scope)). `public` needs `state.mode: git` (the state lives in a separate private repository); with S3 state the config is refused at load (since v0.3.0; v0.2.x only warned) |
| `repos.self` | no | names of other config and state repositories of the owner that this config repo manages; `--classify` marks any change to one `unsafe(self)`, as it does for this config repo (`GITHUB_REPOSITORY`) and its state repository. Refused with `repos.visibility: public`, where the state repository name stays secret |
| `backend.bucket` | s3 only | S3 state bucket |
| `backend.endpoint` | s3 only | S3 endpoint URL |
| `backend.region` | s3 only | S3 region |
| `backend.key_prefix` | s3 only | state key prefix, no leading or trailing `/` |
| `backend.lock` | no | S3 state locking (`use_lockfile`); default `false`, see [State locking](#plan-all-and-apply-all) |
| `env_file` | no | env file for `op run --env-file`, relative to the config repo; default `op.env` |
| `ci.runner`, `ci.watch` | no | the CI callers' runner and the workflows the drift run watches; see [CI](#ci) |
| `ci.unsafe` | no | `hold` (default) or `auto`: what CI does with an unsafe plan on `main`. `hold` waits for a dispatch with `approve_digest`; `auto` applies the plan current at the push or dispatch like a safe plan, unsafe changes included, including drift the pull request did not show (a collaborator or label added on GitHub is removed). Prerequisite: a ruleset on `main` that requires a pull request, with no bypass. Kind user: only a push or merge by the owner (actor and re-run actor) applies unsafe changes; anyone else's push, an App's bot included, is held as under `hold`. Refused with `repos.visibility: public`. Run `upgrade` after changing it ([docs/ci.md](docs/ci.md#unsafe-plans-applied-on-merge-ciunsafe-auto)) |

`backend` is required for `state.mode: s3` and refused for `git`. State keys
are `repos/<repo>.tfstate` and `org.tfstate`, under `<key_prefix>/` in S3 and
under the state path on the state branch in git mode. Stacks are named `repos/<repo>` and `org` in
`.plans/summary.txt`, `unsupported.txt` and every log line.

Every config file starts with a `$schema` header that names the engine
version:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/<version>/schema/repo.schema.json
```

The schema name is one of `config`, `repo`, `org`, `members`, `teams`,
`runner-groups`, `custom-properties`, `org-rulesets` (for
`org/rulesets.yaml`), `dependabot-policy` (for `dependabot-policy.yaml`) or
`dependabot-repo` (for `dependabot/<repo>.yaml`). `validate` warns when a header's version differs from
the running engine's version. `validate` uses the schemas embedded in the
engine, so it needs no network.

## Commands

Full reference: [docs/reference/cli.md](docs/reference/cli.md) and [exit codes](docs/reference/exit-codes.md).

| Command | Does |
|---|---|
| `validate [--ci-scope S]` | schema-check every YAML file, plus the YAML restrictions (among them: no two `repos/` file names equal ignoring case; a repo's `access.teams` must name teams in `org/teams.yaml` when that file exists; every `dependabot/R.yaml` needs `repos/R.yaml` of the same name, case included, and is refused beside a `repositories.R` entry; `repositories:` in `dependabot-policy.yaml` is a deprecation warning); `--ci-scope` (the CI workflows pass theirs) fails when it differs from `repos.visibility` |
| `plan --repo R` / `plan --org` | validate, preflight, then init and plan one stack; `--require adopt-clean\|no-changes\|creates-repo` gates it |
| `apply --repo R` / `apply --org` | apply the saved plan file; refuses without one |
| `refresh --repo R` / `refresh --org` | plan a refresh-only run into the plan file (after an object was re-created on GitHub) |
| `plan-all [--jobs N]` / `apply-all` | plan-all: every repo then the org (N repo stacks at once, default 4); apply-all: the org, then every repo; `plan-all --require adopt-clean\|no-changes` gates every stack; `plan-all --only repos/A,repos/B\|org` plans only those stacks (an empty value is refused, exit 2) |
| `new --repo R` | write `repos/R.yaml` (`visibility: private`; `public` under `repos.visibility: public`) for a repository GitHub does not have yet; refuses an existing one, and a `repos/` file whose name equals R ignoring case |
| `plans pack --out F` / `plans unpack --in F --digest D` | the plan job's `.plans/`, sealed with the state key, for the apply job (CI); with `--secrets env` they need only `GITHUB_YAML_STATE_KEY` |
| `changed --base REF` | JSON list of stacks a git diff touches, e.g. `[{"kind":"repo","repo":"web"},{"kind":"org"}]`; `dependabot/R.yaml` feeds the repo stack R only |
| `unmanaged` | repos on GitHub without a YAML file; an empty one (no first commit) is listed as `empty (not adoptable yet): R` and does not fail |
| `export` | live GitHub to YAML; an empty repository is skipped (`skipped R: empty repository: push a first commit before adopting`, no file); `--repo R` on one fails (exit 1) |
| `rename --from A --to B` | move a repo's state and YAML, and `dependabot/A.yaml` when it exists, to a new name |
| `forget --repo R --reason transferred\|other\|moved [--new-location O/R] [--tainted-no-id]` | retire a repo that left this owner, or (`moved`) whose visibility left this config repo's scope; removes its `dependabot/R.yaml` too |
| `untaint --repo R` | clear the taint a create that failed part-way left on the repository in state, once GitHub shows it under this owner (see [Plan classification](#plan-classification-adopt-clean), "A create that failed part-way"); refuses, changing nothing, otherwise |
| `label-rename --repo R --from A --to B` | rename a label on GitHub (issues keep it), then its key in `repos/R.yaml` |
| `state push` | git mode: commit and push what a failed run left in `.state/`, without planning or applying |
| `rekey` | git mode: rewrite every state file with `GITHUB_YAML_STATE_KEY_NEXT`; prints only `rekeyed=<n> failed=<n>` |
| `init` | scaffold a new config repo |
| `upgrade [--from vX.Y.Z]` | move the config repo to the running engine version: YAML migrations (among them, `dependabot-policy.yaml` `repositories:` entries move to `dependabot/R.yaml`), `$schema` headers and, for a user config repo in git mode, the managed files (the CI callers and `.github/dependabot.yml`) |
| `adopt-check --repos "NAMES\|missing"` | the adopt workflow's check of its input: prints the repository names to adopt, one per line; exit 1 with one line per refused name |
| `update-resolve --version vX.Y.Z` | the engine updater's one look at a stable release: prints its `version`, `commit`, `sum` and `gomod_sum` as `key=value` lines ([Engine updates](docs/ci.md#engine-updates)) |
| `update-check --version V --commit C --sum S --gomod-sum G` | the engine updater's check before it publishes: exit 1 with one line per finding unless the change staged in git is an upgrade to that release and nothing else; it runs nothing from the checkout |
| `watch-workflows` | exit 1 with one `error:` line per `ci.watch` workflow that is not active; with `--secrets env` it needs only the GitHub token |
| `version` | engine version from Go build info |

## Export, init and upgrade

`export` only reads GitHub: REST `GET` requests, plus read-only GraphQL queries for classic branch protection rules (keyed by pattern, so `release/*` is one entry) and direct team members (token from `GH_TOKEN`, else
`GITHUB_TOKEN`; the scaffolded Taskfile passes `gh auth token`). It never
reads a secret value.

- `export --repo R` writes `repos/R.yaml`; plain `export` does that for
  every repository the owner has, but refuses to overwrite an existing
  `repos/*.yaml` unless `--overwrite` is given; `--missing` writes only the
  repositories that have no file yet.
- `export --org [--protected-admins a,b]` writes `org/{org,members,teams,runner-groups}.yaml`,
  and `org/custom-properties.yaml` and `org/rulesets.yaml` once opted in
  (below). Each protected admin must be an org admin; without the flag they are read
  from the committed `org/org.yaml`.
- Custom properties are opt-in. A config repo is opted in while
  `org/custom-properties.yaml` exists (an org config repo); `plan` uses the
  same rule. Opted in, `export --org` always writes that file (`{}` without
  a definition; enterprise-level definitions are reported, not written),
  a repository export writes `custom_properties` (its values of
  organization-level properties, leaving out a value equal to the
  property's default), and `export --check` compares both. Not opted in,
  every export, `--check` and `--check-unsupported` are as before custom
  properties were managed: no `custom_properties`, no file, and the
  definitions only counted in `org: org custom properties: <n> (not
  managed)`; a definition the YAML could not express (a `true_false` or
  `multi_select` default) fails nothing. The one exception is adoption: an
  `export --org` into a config repo with no `org/org.yaml` yet writes
  `org/custom-properties.yaml` when the organization has an
  organization-level definition, which opts it in, so the `export
  --missing` of `task adopt` that follows writes the values. To opt in
  later, create the file (`{}` is enough) and run `task accept-org` and
  `task accept -- <repo>` (or a full `export --overwrite`). Opted in (or
  adopting), a `true_false` or `multi_select` definition with a default
  fails `export --org`, naming the property (see below).
- Organization rulesets are opt-in by the same rule: a config repo is opted
  in while `org/rulesets.yaml` exists (schema `org-rulesets`), and `plan`
  uses the same rule. The file maps a ruleset name to a `branch` or `tag`
  ruleset in the repository ruleset contract (`target`, `enforcement`,
  `include`, `exclude`, `bypass`, `rules`, without
  `update_allows_fetch_and_merge`) plus the required `repositories`: exactly
  one of `properties` (`include` and `exclude`, each an ordered list of
  `{name, values}`: a property `org/custom-properties.yaml` defines and the
  values to match, sent to GitHub in that order; `validate` refuses an
  undefined property, a property listed twice in one list, a value outside
  a select property's `allowed_values` and a missing
  `org/custom-properties.yaml`) or `names` (`include` and `exclude`
  patterns, `protected`). GitHub keeps the order sent (verified against the
  GitHub REST API on 2026-12-05) and `export` writes GitHub's order, so
  adoption plans no reorder; a list reordered by hand plans one, which
  `--classify` judges safe. Kind `user` refuses the file. Once it exists it
  is authoritative over the rulesets github-yaml can manage: a live
  `branch` or `tag` org ruleset that is in neither the file nor the state
  fails the org plan (`live org rulesets not in org/rulesets.yaml and not
  managed in state`). Push rulesets, enterprise-level rulesets and a
  ruleset github-yaml cannot manage are never listed, imported or changed,
  and `export --org` reports each in `unsupported.txt`. Cannot manage
  means: one selecting repositories by ID, by a system property, by a
  property `org/custom-properties.yaml` cannot hold (not an
  organization-level definition, a value outside its `allowed_values`, or
  no `org/custom-properties.yaml`) or by no repository condition; one with
  a bypass actor type the schema does not take (`User`); one with a
  `required_status_checks` rule without checks; and one with a rule
  provider v6.13.0 cannot keep in state (`merge_queue`,
  `required_deployments`, an `update` rule with
  `update_allows_fetch_and_merge`, or a rule type its org ruleset schema has
  no field for, such as `code_quality`), which any in-place update would
  delete on GitHub (`org ruleset <name>: <rule> (not managed: provider
  v6.13.0 cannot keep it; the whole ruleset is left unmanaged)`). A name in
  the file equal, ignoring case, to one of these unmanaged rulesets fails
  the org plan before OpenTofu runs (`rulesets '<name>': a live org ruleset
  '<live>' exists that github-yaml does not manage (<reason>); rename this
  one or remove that one on GitHub`). Opted in, `export --org` always
  writes the file (`{}` without a ruleset) and reports each live rule or
  rule parameter the contract has no key for (`org ruleset <name>: <rule>
  (not managed)`; the module leaves those as GitHub has them). Not opted
  in, nothing reads org rulesets in full and `export --org` only counts
  them, as before (`org: org rulesets: <n> (not managed)`). Adoption (an
  `export --org` with no `org/org.yaml` yet) writes the file when the
  organization has a `branch` or `tag` ruleset, which opts it in. To opt in
  later, create the file (`{}` is enough) and run `task accept-org`. GitHub
  requires org ruleset names to be unique ignoring case (verified against
  the GitHub REST API on 2026-12-05: 422 `Name must be unique`): two names
  in the file that differ only in case fail the org plan, and so does a
  name that differs from a live ruleset's only in case (use the live
  spelling). A property condition must spell each property name exactly as
  `org/custom-properties.yaml` does: GitHub matches it exactly (verified
  against the GitHub REST API on 2026-12-05: 422 `Invalid property
  'PROJECT' with source 'custom'`), and `validate` refuses another case.
- Actions OIDC claims (orgs only) are opt-in per key of `org/org.yaml`
  `oidc`; `plan` and `export` use the same rule. A key that is absent is
  not managed: neither read nor changed. A present one is authoritative.
  Removing a key stops managing it and changes nothing on GitHub: removing
  `subject_claims` forgets the template from state, and removing
  `custom_properties` leaves the live inclusions as they are:

  ```yaml
  oidc:
    custom_properties: [tier, project]          # repo_property_<name> claims
    subject_claims: [repo, repo_property_tier]  # the org's sub claim template
  ```

  `custom_properties` is the organization's OIDC custom property inclusion
  list: each property is put in every Actions OIDC token of the org as a
  `repo_property_<name>` claim, which cloud trust policies (AWS, Azure,
  GCP) can match on. Provider v6.13.0 has no resource for it, so the org
  stack's API step manages it, as the repo stacks' API step manages
  `community`: the org plan reads the live list after the OpenTofu plan and
  saves the adds and deletes in `.plans/api/org.json`, bound to the hash of
  `org.tfplan`; after the OpenTofu apply the step sends `POST
  /orgs/{org}/actions/oidc/customization/properties/repo` for each add and
  `DELETE …/repo/{name}` for each delete, then reads the list back (a
  failure after the first write is an interrupted apply, exit 75). The plan
  text lists each as `+ oidc.custom_properties.<name>` or `-
  oidc.custom_properties.<name>`, the summary counts them in `
  api-changes=<n>`, `changes.txt` (and so the plan digest) has a line for
  each, and `apply-all` applies an org stack whose OpenTofu plan says `No
  changes.` but whose API step has changes. `[]` removes every
  organization inclusion. Every name must be defined in
  `org/custom-properties.yaml`, spelled as there, and listed once
  (`validate`; a missing file is refused). GitHub matches inclusion names
  case-insensitively (verified against the GitHub REST API on 2026-12-05:
  including a name already included, in any case, returns 422 `Custom
  property name has already been taken`), so a live inclusion spelled in
  another case is no change. Deleting a property definition does not remove
  its inclusion on GitHub (verified on 2026-12-05): remove the name from
  `oidc.custom_properties` in the same change (`validate` makes you), and
  the step deletes the inclusion after the OpenTofu apply deleted the
  definition; a live inclusion whose definition is already gone is not in
  the YAML, so the plan deletes it. Enterprise-level inclusions are never
  changed: one the YAML names counts as included, and export reports them.
  An organization inclusion of a property defined at the enterprise level
  (`GET /orgs/{org}/properties/schema` lists it with `source_type`
  `enterprise`) is not dangling either: the YAML cannot name it
  (`validate` wants a definition in `org/custom-properties.yaml`), the
  plan never deletes it, and export reports it as `org oidc custom
  property <name>: enterprise-level (not managed)`. Only an inclusion whose
  property exists nowhere is deleted.
  A step write that finds its change already made (422 on an add, 404 on a
  delete) is done when the read-back agrees.

  `subject_claims` is the organization's OIDC subject (`sub`) claim
  template, in order:
  `github_actions_organization_oidc_subject_claim_customization_template`
  with `include_claim_keys`. A live template is imported (ID: the org
  login); GitHub answers 404 when the org has none (verified against the
  GitHub REST API on 2026-12-05), and the plan creates it. Removing the key
  forgets the resource: the org stack plans in a copy of its root whose
  module has no `oidc.tf` and whose `removed` block (`destroy = false`)
  drops the template from state, so GitHub keeps the template as it is.
  The plan never runs the provider's delete, which would set the template
  to `repo, context` and change `sub` for every repository. Keys take only
  letters, digits and underscores, are listed once, and a
  `repo_property_<name>` key must name a property `oidc.custom_properties`
  includes (`validate`); a property included only at the enterprise level
  is not supported in `subject_claims` yet (`validate` cannot see GitHub's
  enterprise inclusions, so it refuses the key). `use_immutable_subject`
  is not managed; export reports it when `true`, and whether the
  provider's write changes it is not verified.

  `--classify` marks a removal from the inclusion list and any create,
  update or delete of the subject template `oidc-claims-changed` (trust
  policies match on these claims; a create replaces GitHub's default `sub`
  for every repository of the org); an addition to the list is safe, and
  forgetting the template (the key removed) is `forget`. Opted in to a
  key, `export --org` always writes it (the list from GitHub, as `[]` when
  empty; the template from GitHub, or the committed value, reported, when
  GitHub has none, which the plan then creates) and `export --check`
  compares it; a read error fails the export. Both because an
  `org/org.yaml` without the key would opt out. An inclusion whose
  definition is gone is left out and reported (the plan removes it).
  Adoption (an `export --org` with no `org/org.yaml` yet) writes each key
  only when it adopts something with no change to plan: a non-empty list
  in which every name has an organization-level definition, and a template
  whose `repo_property_<name>` keys name included properties; anything
  else is reported and stays unmanaged. Not opted in, nothing reads the
  OIDC settings and `unsupported.txt` has no line for them: a line there
  would change `export --check-unsupported` for every config repo of an
  org that has them. Kind `user` refuses `oidc`. Out of scope: the
  per-repository subject template and the enterprise inclusion list.
- A custom property's `default_value` is allowed only with `required:
  true`, and `required: true` needs a `default_value`: GitHub refuses a
  default on a property that is not required (`422 Validation failed:
  Default value must be empty`, verified against the GitHub REST API on
  2026-12-05). `validate`, the schema and the org module refuse it.
- A custom property's `value_type` cannot change on GitHub (`422 Unable to
  save '<name>'. Value type cannot be changed.`, with or without repository
  values; verified against the GitHub REST API on 2026-12-05), and the
  provider would plan the change in place. So an org plan replaces every
  definition whose `value_type` in `org/custom-properties.yaml` differs from
  the live one (`tofu plan -replace`): the delete clears that property's
  value on every repository until the repo stacks, applied after the org
  stack, set them again under the new type (their values are replaced too,
  as `property_type` cannot change in place). The plan is unsafe
  (`replace`).
- Archived repositories keep their custom property values managed: GitHub
  accepts value writes on an archived repository (verified against the
  GitHub REST API on 2026-12-05).
- Opted in, repository values are authoritative and git is the source of
  truth. A live value of a property `org/custom-properties.yaml` defines
  that neither the repo file nor `defaults.yaml` sets, and that the repo
  stack's state does not hold, is cleared: the repo plan adds it to the API
  step, which after the OpenTofu apply sends one `PATCH
  /repos/{owner}/{repo}/properties/values` with `"value": null` for every
  such property and reads the values back (a value left is an interrupted
  apply, exit 75; a value equal to the property's `default_value` on
  GitHub counts as cleared, as GitHub falls back to a required property's
  default). Apply refuses a stale clear, telling to plan again: one of a
  property the YAML now sets, and, read before any write of the step, one
  whose live value changed since plan; a value already gone is left out of
  the request. The plan text lists each as `- custom_properties.<name>:
  <live> -> (cleared)`, the summary counts it in ` api-changes=<n>`,
  `changes.txt` (and so the plan digest) has a line for it, and
  `--classify` marks it `property-cleared`. A value the state holds that
  the YAML dropped is a planned delete instead (`delete`), never cleared
  twice. GitHub cannot clear the value of a required property: a live value
  equal to its `default_value` is accepted, and any other fails the repo
  plan before OpenTofu runs (`live values of required custom properties not
  in the repo file or defaults.yaml: <name>=<value>`): set it in YAML.
  Enterprise-level properties' values are never touched. A property deleted
  between plan and apply makes GitHub refuse the clear with `422`; the step
  then reads the values back and counts the clear as done only when none of
  its properties has a value left, and fails otherwise. GitHub refuses
  such a request whole (`422 Unexpected property`, verified on
  2026-12-05), so the other clears are retried by the next plan.
- A `true_false` or `multi_select` custom property cannot have a
  `default_value`, and so cannot be `required: true` (GitHub needs a
  default for a required property); `validate`, the schema and the org
  module refuse both. The provider (integrations/github v6.13.0) reads the
  default back through go-github's `DefaultValueString`, which is empty
  for every type but `string`, `single_select` and `url`, so such a
  default would plan an update on every run. For a `true_false` with a
  default, use `single_select` with `allowed_values: ["true", "false"]`;
  for a `multi_select`, leave the default out (or use `single_select` if
  one value is enough). The restriction lifts once the provider reads
  these defaults back.
- Every writing export (all but `--check`, and `--check-unsupported` without
  `--update`) writes `unsupported.txt`: sorted `<stack>: <item>` lines. A
  full export replaces its `repos/` lines; `--repo`, `--org` and `--missing`
  replace only their stacks' lines. `rename` and `forget` move or drop a
  repository's lines. In scope `public` the file lives in the state
  repository, and the export commits and pushes it there in one
  `state: unsupported (<config-repo>@<sha>)` commit before it exits.
- `export --check` re-exports every committed file in memory and lists
  `differs: <path>` / `missing: <path>` (exit 1); it proves an adoption only
  until the first edit. `export --check-unsupported` compares only the live
  unsupported list with `unsupported.txt` (`+ <line>` / `- <line>`, exit 1),
  and `--update` rewrites `unsupported.txt` to accept it. An item either
  side records as not readable with the token is left out of the comparison
  and named on stderr (`export: <stack>: <item>: not readable, not
  compared`); it changes neither the output nor the exit code.
- Export writes no import IDs: `plan` resolves them on every run (see
  "Import resolution").
- Each run prints `unsupported: <stack>: <item>` for live settings the YAML
  contract cannot express (webhooks, Actions secrets, org rulesets of a
  config repo without `org/rulesets.yaml`, and push or enterprise-level org
  rulesets, enterprise-level custom properties and their values, a custom property's
  `regex` or `require_explicit_values`, unmodeled ruleset rules, environment reviewers, the built-in
  `Default` runner group when it is not at GitHub's defaults, the fork
  source of a non-public fork (`fork` is for public repositories only), settings
  the token cannot read, and so on). Settle each before the first apply.
- Every value is the one the provider reads back, so an adoption plan is
  import-only. Archived repositories omit `merge` and `allow_forking`,
  which the provider does not read for them, and
  `security.vulnerability_alerts` and `security.dependabot_security_updates`,
  which have no resource on an archived repository; their child resources
  are still exported. Collaborators of a personal repository are
  written as `push` (the provider requires it) and the owner is left out.
  Logins keep GitHub's casing. `pages` is always written as null (not
  managed; a live site is reported), and `security.secret_scanning*` only
  when GitHub returns both keys and no `advanced_security` (otherwise null
  and reported; always null, unreported, for an archived repository). A repository that now resolves under another owner
  or name (transferred, renamed, or a name that differs only in case) is an
  error containing `resolves to`; an empty repository is skipped by
  `export` (no file) and reported by `export --check` and
  `--check-unsupported`. `internal/export/repo.go` and `org.go` list
  the endpoint behind every key.

`org.yaml` `settings` is filled from `GET /orgs/{org}`; every argument of
`github_organization_settings` except `billing_email`:

| `settings` key (provider argument) | `GET /orgs/{org}` field | When the field is null or absent |
|---|---|---|
| `advanced_security_enabled_for_new_repositories` | `advanced_security_enabled_for_new_repositories` | reported, not written |
| `blog` | `blog` | null: written as `""`; absent: reported, not written |
| `company` | `company` | null: written as `""`; absent: reported, not written |
| `default_repository_permission` | `default_repository_permission` | reported, not written |
| `dependabot_alerts_enabled_for_new_repositories` | `dependabot_alerts_enabled_for_new_repositories` | reported, not written |
| `dependabot_security_updates_enabled_for_new_repositories` | `dependabot_security_updates_enabled_for_new_repositories` | reported, not written |
| `dependency_graph_enabled_for_new_repositories` | `dependency_graph_enabled_for_new_repositories` | reported, not written |
| `description` | `description` | null: written as `""`; absent: reported, not written |
| `email` | `email` | null: written as `""`; absent: reported, not written |
| `has_organization_projects` | `has_organization_projects` | reported, not written |
| `has_repository_projects` | `has_repository_projects` | reported, not written |
| `location` | `location` | null: written as `""`; absent: reported, not written |
| `members_can_create_internal_repositories` | `members_can_create_internal_repositories` | reported, not written |
| `members_can_create_pages` | `members_can_create_pages` | reported, not written |
| `members_can_create_private_pages` | `members_can_create_private_pages` | reported, not written |
| `members_can_create_private_repositories` | `members_can_create_private_repositories` | reported, not written |
| `members_can_create_public_pages` | `members_can_create_public_pages` | reported, not written |
| `members_can_create_public_repositories` | `members_can_create_public_repositories` | reported, not written |
| `members_can_create_repositories` | `members_can_create_repositories` | reported, not written |
| `members_can_fork_private_repositories` | `members_can_fork_private_repositories` | reported, not written |
| `name` | `name` | null: written as `""`; absent: reported, not written |
| `secret_scanning_enabled_for_new_repositories` | `secret_scanning_enabled_for_new_repositories` | reported, not written |
| `secret_scanning_push_protection_enabled_for_new_repositories` | `secret_scanning_push_protection_enabled_for_new_repositories` | reported, not written |
| `twitter_username` | `twitter_username` | null: written as `""`; absent: reported, not written |
| `web_commit_signoff_required` | `web_commit_signoff_required` | reported, not written |

`init --owner O --kind user|org [--state git|s3] [--visibility public|private|all]
[--bucket B --endpoint URL --region R --key-prefix P] [--module M]
[--engine-version vX.Y.Z] [--runner R] [--dir D]` creates a config repository. `--state`
defaults to `git` and `--visibility` to `all`; the four S3 flags are required
with `--state s3` and refused otherwise, and `--visibility public` needs
`--state git`. `--runner` (default `ubuntu-latest`) is written to `ci.runner`
and into the CI callers; it is only for `--kind user` with `--state git`,
never `ubuntu-slim`, and with `--visibility public` it must be
`ubuntu-latest`, `ubuntu-NN.NN` or `ubuntu-NN.NN-arm`. It writes `github-yaml.yaml`, `op.env`
(commented `op://<vault>/<item>/<field>` placeholders only; no S3 lines in
git mode), `defaults.yaml`, `repos/`, `org/` (orgs), `.gitignore` (with
`.state/`, and for `--visibility public` also `op.env` and
`unsupported.txt`), `Taskfile.yml`, `README.md`, `.github/dependabot.yml`
and, for `--kind user` with `--state git`, the CI callers
`.github/workflows/github-as-code.yml`, `rotate-state-key.yml` and
`adopt.yml`; for `--kind org` with `--state git` and `--runner`, outside
`--visibility public`, the same three (see [CI](#ci)). The callers pin the
commit of the engine release, which `init` resolves through the Go proxy
and `git ls-remote` before it writes anything, so it needs the network (as
`go get` below does). For an organization without callers it prints why:
no `--runner` (and how to add them later), scope `public`, or state mode s3. `go.mod` and `go.sum` come from
`go mod init <module>` (`--module`, default `github.com/<owner>/github-config`)
and `go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@<version>`.
`init` pins the version the binary reports, which is the version Go records
in the build info. A binary from `go run …@vX.Y.Z` or `go install …@vX.Y.Z`
reports `vX.Y.Z`. A `go build` from a git checkout reports what Go derives
from the commit: a checkout at a release tag reports that tag; a commit
after the latest tag reports a pseudo-version, for example
`v0.3.1-0.<yyyymmddhhmmss>-<12-hex commit>` after `v0.3.0`; either gets
`+dirty` when the tree has uncommitted changes. A build without VCS data
(`-buildvcs=false`) reports `(devel)`, which `init` refuses. Pass
`--engine-version vX.Y.Z` to pin a release.

`upgrade` moves a config repo to the running engine version. It reads the
config's version from the `$schema` headers (they must agree; `--from`
overrides), runs the registered YAML migrations between the two (the one
for v0.3.0 adds `ci:` to a user config repo in git mode), and rewrites every
header. For a user config repo in git mode it then re-renders the managed
files from `github-yaml.yaml`: the CI callers and `.github/dependabot.yml`,
pinned to the commit of the running release, which it resolves through the
Go proxy and `git ls-remote` (so it needs the network). Each managed file
records the hash of its render in its first line:

- a file that matches its hash is rewritten, and a missing one is written
  (a deleted caller comes back);
- a file edited by hand is left; the new render goes to `<file>.new` and
  `upgrade` exits 1. Replace the file with it (`mv <file>.new <file>`) and
  run `upgrade` again; a managed file cannot keep a hand edit;
- since v0.5.0 every scope renders `adopt.yml`, so a change of
  `repos.visibility` rewrites it like any caller (before, `upgrade`
  removed it in scope `public`).

The first upgrade from v0.2.6 converts its workflows and takes `ci.runner`
from their `runs-on`; it exits 2 before writing anything when they do not
name one runner, or when `repos.visibility` is `public` and that runner is
not a GitHub-hosted label (see [docs/upgrading.md](docs/upgrading.md),
"v0.2.6 to v0.3.0"). `upgrade` runs only from a release build (`go tool
github-yaml upgrade` from the config repo). It refuses `(devel)` and
pseudo-version builds, headers that name `main` (pass `--from vX.Y.Z`), and
a config written for a newer release than the engine (`downgrades are not
supported`; to go back, see "Rollback" in docs/upgrading.md).

## Running OpenTofu

`plan`, `apply`, `refresh`, `plan-all`, `apply-all`, `rename`, `forget`,
`untaint`, `state push`, `rekey` and `watch-workflows` (when `ci.watch` is not empty)
run inside exactly one `op run --env-file=<env_file> --`
(unless credentials come from the environment, see [1Password](#1password)): unless `GITHUB_YAML_IN_OP`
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
  reach stderr (see [Limits](#limits)).

`tofu version` runs with none of those credentials or overrides.

### plan-all and apply-all

`plan-all` plans every repo stack (`--jobs N` at a time, default 4, minimum
1), then the org stack,
and writes `.plans/summary.txt`: one `<stack>: <summary line>` or
`<stack>: error: …` line per stack it attempted. A single `plan --repo R` /
`plan --org` rewrites that stack's line (appending it when plan-all did not
list the stack; with no summary yet it writes none) and drops the `# digest`
line, since the digest no longer describes the whole tree. A failed plan,
at any
step, leaves no plan file.

`apply-all` takes the stacks the summary lists, refuses when one line is an
error or one of those stacks has no saved plan, and then decides from each
plan file itself: it runs `tofu show` on every `.tfplan` with that
stack's environment and applies, one at a time, those that are not
`No changes.` (an outputs-only plan is applied), the org stack first, then
the repo stacks: repo stacks reference the teams, settings and Actions policy
the org stack manages. It stops at the first failure, so a
failed org apply applies no repo. A plan whose `tofu show` said `No changes.` at plan time
leaves `<plan>.tfplan.nochanges`, the plan file's SHA-256; `apply-all`
skips that stack without `tofu init` or `tofu show` while the plan file
still has that hash, so applying one stack of many does not open the
others.

**State locking** is off unless `backend.lock: true` is set in
`github-yaml.yaml`; then `init` passes `-backend-config=use_lockfile=true`.
Turn it on only once locking is proven on the state store (it is not yet, see
[Status](#status)); until then, run one operator at a time. See
[Limits](#limits).

### Preflight

`plan`, `plan-all` and `refresh` validate the tree, then make read-only GitHub calls with
`GH_TOKEN` or `GITHUB_TOKEN` (and `GITHUB_API_URL`) from the environment, before
any OpenTofu call:

- org stack: warns when `members.yaml` adds members beyond the org's
  `plan.filled_seats` of `plan.seats` (a paid seat). A live member, team or
  runner group that YAML does not list fails the org plan after OpenTofu
  planned it, unless the plan deletes it (it is still in state, so removing
  it from YAML removes it on GitHub). A plan that would switch org Actions
  (`actions.enabled_repositories`) to `selected`, or change them while they
  are on `selected` with no repositories, also fails the org plan:
  switching org Actions to selected repositories is not supported from
  YAML; set it in GitHub, then re-export (an org already on `selected` with
  repositories plans as usual).
- repo stack: fails when the effective visibility is `public` and either the
  effective `runner_group` is set or the repository has self-hosted runners.
  Effective = repo file key (an explicit `null` opts out), else
  `defaults.yaml` (ignored for archived repos), else `private` / none.
- repo stack: one `GET /repos/{owner}/{repo}` (a 404 is a create and
  passes). In scope `public` or `private`, it fails when the live visibility
  is outside the scope. In every scope, it fails when a live, non-archived
  repository comes back without its merge settings (`allow_squash_merge`
  absent or null): GitHub shows them only to a token that can push
  (Contents read and write, and the repository in a fine-grained PAT's
  selection), and a plan without them reads every merge setting as unset
  and plans an update of each repository. The error is `preflight: repo <r>:
  the token cannot see merge settings (GitHub shows them only to a token
  that can push: Contents read and write, and the repository in its
  selection); give the plan token Contents: read and write and make sure it
  covers this repository`. The org
  stack has no merge settings and is not checked.
- prints `github-yaml: info: token expires: <YYYY-MM-DD>` (or
  `github-yaml: info: token expiry: not reported`) and warns when the token expires within 30 days.

For an organization, preflight reads GitHub with the operator's own token,
since the CLI does not mint a GitHub App token (future work). Export it before
running, e.g. `GH_TOKEN=$(env -u GITHUB_TOKEN gh auth token)`; it needs
`read:org`. Exporting an organization's repositories also reads its runner
groups, which needs `admin:org` on a classic PAT or OAuth token (as `gh auth
login` issues), or the organization "Self-hosted runners" read permission on
a fine-grained token or GitHub App. A config repo that has opted in to
custom properties (`org/custom-properties.yaml` exists) also needs the
organization "Custom properties" read permission on a fine-grained token or
GitHub App, for the definitions (GitHub's permission data,
github/docs@65078419f0c9041fbb2540a2d561b490af7d558c); which classic scope
covers it is not verified. A repository's values need only Metadata read.
Opted in, a plan fails when the token cannot read the definitions; an
`export --org` reports them as unreadable and writes no
`org/custom-properties.yaml`. A repository export fails when it cannot read
the repository's values (repository "Custom properties" read or Metadata
read) or the definitions (organization "Custom properties" read), naming
the repository and the permission: an export without the values would make
the next plan clear every live value.
Without the file nothing asks for them (an `export --org` counts them, as
it always has). A config repo that has opted in to org rulesets
(`org/rulesets.yaml` exists) also needs the organization "Administration"
permission on a fine-grained token or GitHub App: GitHub's permission data
(github/docs@65078419f0c9041fbb2540a2d561b490af7d558c,
`src/github-apps/data/fpt-2022-11-28/`) lists Administration write for every
`/orgs/{org}/rulesets` endpoint, the GET ones included; not verified live.
Without the file nothing asks for them. A config repo that has opted in to
an `org/org.yaml` `oidc` key also needs the organization "Administration"
permission: GitHub's permission data
(github/docs@65078419f0c9041fbb2540a2d561b490af7d558c,
`src/github-apps/data/fpt-2022-11-28/`) lists Administration read for `GET
/orgs/{org}/actions/oidc/customization/properties/repo` and `GET
…/customization/sub`, and Administration write for the `POST`, `DELETE`
and `PUT` that change them; a classic token needs `read:org` to read and
`admin:org` (the inclusion list) or `write:org` (the subject template) to
write, per GitHub's REST description. Not verified live. Without the key
nothing asks for them. The scaffolded Taskfile always passes the operator's gh token to
`export`, `unmanaged` and `new`, and for an organization also to `plan`,
`plan-all`, `refresh`, `forget` and `untaint`; for an organization in state
mode git it passes it as `GITHUB_TOKEN` (and removes `GH_TOKEN`) to those five
and to `apply`, `apply-all`, `rekey`, `state push` and `rename`, because git
clones and pushes the state branch with `GITHUB_TOKEN` and the organization's
`op.env` holds only the App. A user's `plan`, `plan-all`, `refresh`, `forget`
and `untaint` keep the token from `op.env`, so the expiry warning checks the
token OpenTofu uses. For an organization the merge-settings check therefore
reads with the operator's token (a classic token with `repo` sees merge
settings; a fine-grained one needs Contents read and write), not the App:
the organization's GitHub App, and any read-only App a future organization
CI plans with, needs the repository permission Contents: read and write
too, or its plans read every merge setting as unset. In CI, an
organization config repository in state mode git with `ci.runner` set plans
and applies with two GitHub Apps whose installation tokens the workflow
mints; each token is also the `GITHUB_TOKEN` git uses on the state branch
(see [docs/ci.md](docs/ci.md#organizations)). For a user outside `repos.visibility: public`,
`unmanaged` and a full or `--missing` export list the token holder's own
repositories (`/user/repos`), so they refuse (exit 2) a token whose `GET
/user` login is not `owner`. The CLI strips `GH_TOKEN` and `GITHUB_TOKEN` from every `tofu`
child of an organization, so OpenTofu still authenticates only as the App.

### Import resolution

Import IDs are generated by code at plan time, the same way on every run; no
operator writes or commits an import file. Before `tofu init`, every `plan`,
`plan-all` job and `refresh` resolves the stack's import map from live
GitHub (`internal/imports`, the endpoint walk `export` also uses, with the
same skip rules) on the invocation's one client, so every job shares its
waits and retry budget. The map is written to the git-ignored
`.plans/imports/repos/<repo>.json` or `.plans/imports/org.json` and passed as
`-var imports_file=<path>`; `plan-all` never deletes `.plans/imports/`,
because a saved plan reads its imports file again at apply. The roots import
only what the YAML declares and list every other live object of a keyed
section in `output "unmanaged"` (`<section>[<key>]`, sorted).

- A failed resolution (an API error, a spent retry budget) fails the stack
  as `<stack>: imports: …` and starts no OpenTofu call for it; the other
  stacks are planned. Only a definite 404 for the repository gives an empty
  map (the repository is then created).
- A repository whose live owner or name differs from the file name (a
  rename or transfer that GitHub answers with a redirect, or a case-only
  difference) fails with `imports: <owner>/<repo> resolves to <full_name>; …`.
- A ruleset, deploy key, environment or custom property value whose YAML
  key matches a live key only when case is ignored fails with `imports:
  <section> '<yaml>' differs only in case from live '<live>'; use the live
  spelling`, and so does an `org/custom-properties.yaml` name that matches
  a live definition only when case is ignored (org plan). Variable names
  must be uppercase (schema). Org members, teams and runner groups are
  imported case-insensitively and re-keyed to the YAML spelling. GitHub
  matches custom property names case-insensitively too (verified against
  the GitHub REST API on 2026-12-05: a definition read or a repository value
  written under another case reaches the existing property), but the
  provider (integrations/github v6.13.0) reads a repository's value back by
  the exact name, so a re-cased name would plan the value again on every
  run: spell every property name as GitHub has it (export does). A
  repository file must spell a name as `org/custom-properties.yaml` does
  (`validate`); two names in that file that differ only in case fail the
  org plan, and so does a key re-cased against the state.
- A ruleset (an org ruleset too) or deploy key whose state ID differs from
  its live ID (deleted and re-created on GitHub) fails with `<section>[<key>] was recreated on
  GitHub (state <old>, live <new>); run: task refresh -- <stack flag>, then
  (owner go) task apply -- <stack flag>`. `refresh` plans
  `tofu plan -refresh-only` into the stack's plan file and prints
  `Refresh-only: <n> changed outside OpenTofu`; applying it drops the stale
  instance from state (never `state rm`), and the next plan imports the live
  ID. A re-created classic branch protection is not detected this way (its
  state holds a node ID); it plans a create.

### Plan classification (`adopt-clean`)

Full reference, with every reason and `--require` gate: [docs/reference/plan-output.md](docs/reference/plan-output.md).

`plan` prints the summary line and either `adopt-clean` or the paths that are
not state-only, from `tofu show -json`:

- imports (no-op or update) and data reads are fine;
- a create, delete, replace or forget of any resource is reported as
  `<address> (create)` and so on;
- an update reports each top-level attribute whose value changes (unknown
  after apply counts as a change) as `<address>.<attr>`, unless it is
  state-only: `archive_on_destroy`, `ignore_vulnerability_alerts_during_read`
  and `downgrade_on_destroy` on any resource, plus, on
  `module.repository.github_repository.this` only when `archived` is true
  before and after, the nine merge attributes the provider plans but never
  sends for an archived repository (`allow_merge_commit`,
  `allow_squash_merge`, `allow_rebase_merge`, `allow_auto_merge`,
  `delete_branch_on_merge`, `squash_merge_commit_title`,
  `squash_merge_commit_message`, `merge_commit_title`, `merge_commit_message`),
  and `vulnerability_alerts` on that resource when an import left it null:
  provider 6.13.0 reads it only when the repository response has
  `security_and_analysis`, which GitHub leaves out for a private repository
  without Advanced Security, so the plan sets the value export read from
  `GET .../vulnerability-alerts` (the apply sends that same value);
- `terraform_data.schema` and `terraform_data.guard` are ignored.

A visibility change of an existing repository is printed as a warning
(`warning: visibility of <owner>/<repo> changes from <a> to <b>`); with
`--log summary`, which names no repository there, as
`warning: visibility-change (<n> stack(s))`.
A repo stack whose state holds a managed resource fails as `vanished: …`
when the plan creates `github_repository.this`; its plan file is removed.
That planned create is the only signal: a failed `tofu plan` is always
reported as a plan error, whatever it says (provider 6.13.0's
`data.github_repository` returns null attributes, not a 404 error, for a
missing repository). Any failure after `tofu plan` (show, JSON parsing,
the guard) removes the plan file too, so `apply` refuses. A missing state, a
state with no resources (as `forget` leaves it) and one with only data
sources count as empty. Every stack error, `vanished` included, carries the
full OpenTofu output of that stack.

A plan that deletes or replaces a `github_repository` fails its stack, in
every stack and whatever `--classify` or `ci.unsafe` say, and its plan file
is removed, so neither `apply` nor CI can apply it. With
`archive_on_destroy = true` a replace would archive the existing repository
and then fail to create one under the same name; a plain delete would
archive it. The error names the repository and why the plan replaces it:
the attributes in the plan's `replace_paths` (provider 6.13.0 forces a new
repository when `fork`, `source_owner` or `source_repo` change; the module
lists them in `ignore_changes`, so a YAML edit alone does not plan that),
a tainted instance,
or the plan's `action_reason`. Change the YAML back; to retire a
repository set `archived: true`. Re-creating or deleting a repository is a
manual owner action outside github-yaml. A replace is checked before the
`vanished` check, so it is never reported as a vanished repository. The
repo root always declares `github_repository.this`, so a plain delete
means a stale engine tree or a bug.

**A create that failed part-way.** GitHub can create a repository and the
same apply then fail. With a fine-grained PAT limited to selected
repositories this is what happens: GitHub does not add a repository the
token creates to that token's selection, so the provider's next writes to
it fail, and the state keeps `github_repository.this` tainted, usually
without a repository ID. The next plan would replace it and is refused, as
above. Add the repository to the selection of every fine-grained PAT that
reads or writes it (in CI, `GHYAML_READ_TOKEN` and `GHYAML_WRITE_TOKEN`),
then run `untaint --repo R` (`task untaint -- --repo R`). It checks that
`GET /repos/<owner>/R` answers 200 under this owner by that name and, when
the state holds a repository ID, with that ID; any other answer, a 404
included (a token that cannot see a private repository gets 404 too), is
refused and nothing is changed. It then runs `tofu untaint
module.repository.github_repository.this` on the stack's state, and
nothing else. The state is written as every state write is (encrypted with
`GITHUB_YAML_STATE_KEY` when it is set, never with
`GITHUB_YAML_STATE_KEY_NEXT`), and in state mode git it is committed and
pushed like a `rename`. The next plan
refreshes the repository instead of replacing it. If GitHub does not have
the repository, retire the state with `forget --reason other
--tainted-no-id` instead (see [State moves](#state-moves)).

**A repository archived on GitHub first.** Archive a managed repository
by setting `archived: true` in its YAML: the apply archives it and forgets
its Dependabot alerts and security updates resources in one step (GitHub
turns security updates off on archive; neither setting is managed on an
archived repository, and `validate` warns when its YAML sets one). Secret
scanning and push protection are not managed on an archived repository either
(GitHub turns push protection off on archive), so `security.secret_scanning*`
plans no change there and `validate` warns when the YAML sets them. Archived on GitHub while the
stack's state still holds that resource, the repository cannot be planned:
the provider's Read of the resource fails on an archived repository. `plan`
refuses such a stack before OpenTofu runs (`<owner>/R is archived on
GitHub, but the state still holds its Dependabot alerts resource, ...;
nothing was planned`). Unarchive it on GitHub, set `archived: true` in
`repos/R.yaml`, then plan and apply.

### Gates (`--require`)

The summary line gains ` CREATES REPOSITORY` when the plan creates the
repository and ` live-not-in-yaml=<n>` when the root's `unmanaged` output
lists live objects the YAML does not declare (each is printed as
`  live, not in YAML: <section>[<key>]`). The environment `github-pages`
and its deployment branch policies are not listed while the YAML does not
declare `github-pages`: GitHub creates them whenever Pages is on. Declared,
`github-pages` is managed like any environment, and `export` still writes
it, so `export --check` reports it for a repository whose Pages the engine
turned on. Gates read `resource_changes` of
`tofu show -json`, never the summary text, and ignore output changes:

- `adopt-clean` fails on a repository create, on live objects not in YAML,
  or on a plan that is not adopt-clean;
- `no-changes` fails on a repository create, on live objects not in YAML, or
  on any resource change (an outputs-only plan passes); it also fails when
  the GitHub token expires within 14 days (`token expires <date>; rotate it`);
- `creates-repo` (single `plan` only) fails unless the plan creates the
  repository, and on any import, delete or live object not in YAML.

A stack that fails its gate has its plan file removed and its summary line
becomes `<stack>: error: gate <req> failed: <reason>`, so neither `apply` nor
`apply-all` applies anything from it; the command exits 1. The token-expiry
check of `no-changes` is the exception: it keeps every plan file and summary
line (so `apply` and `apply-all` can still apply them), prints `token
expires <date>; rotate it` and exits 1. A token expiring within 30 days
also adds `# warning: …` to `summary.txt`.

### State moves

`rename` and `forget` move state only through OpenTofu: `tofu state
pull` / `state push` from a throwaway root that holds only the backend (S3,
or in git mode the local backend on the state clone, encrypted with the
state key). Plaintext copies live only in a `0700` temporary directory
removed when the command ends. In git mode both commit and push the state
files they wrote, like any state write.
They refuse to push onto a key that holds managed resources and pull each
write back to check it. After a verified copy, the source object is
**emptied**: a state with no resources, the same lineage and a higher serial
is pushed over it.

- `rename` copies the state to the new key and empties the old one, so a
  revived `repos/<from>.yaml` cannot give two stacks one repository. It then
  `git mv`s `repos/<from>.yaml` and writes and
  stages the marker `renamed/<from>.yaml` (`to: <name>`, `renamed_on:
  <YYYY-MM-DD>`; plain YAML without a `$schema` header, like `forgotten/`).
  `changed` accepts a renamed repo file (`R… repos/a.yaml repos/b.yaml`, or
  `D repos/a.yaml` with `A repos/b.yaml`) only
  when the same diff adds that marker with `to: b`; the result is stack `b`
  (plus the org for an organization). Without the marker a renamed repo file
  is an error. `validate` ignores `renamed/` and `forgotten/`. A
  `dependabot/<from>.yaml` moves with `git mv` to `dependabot/<to>.yaml`.
  `rename` refuses, changing nothing, inside a git work tree when that file
  is untracked (`git add` it first), when `dependabot-policy.yaml` has a
  `repositories.<from>` or `repositories.<to>` entry, or when a different
  file is already at the target.
- A state that holds `github_repository_pages`,
  `github_repository_vulnerability_alerts` (every repository that is not
  archived) or `github_repository_dependabot_security_updates` is renamed
  on GitHub first. Their `repository` is ForceNew in provider 6.13.0 and
  never refreshed, so `rename` rewrites it
  to the new name, and the next plan reads them by that name. `rename`
  therefore first checks that `GET /repos/<owner>/<to>` answers under the
  owner with the repository ID in state, and refuses, changing nothing,
  when it does not (a 404 means: rename on GitHub, then run `rename`). A
  state without any of them may still be moved first and renamed on
  GitHub by the next plan.
- With `state.mode: git` on a case-insensitive disk (macOS by default), a
  case-only rename (`--from demo --to Demo`) is refused before any state is
  read: both keys are one file in `.state/`. Run it from a checkout on a
  case-sensitive disk.
- A rename is not entirely in place on GitHub: in provider 6.13.0
  `github_repository_deploy_key` and
  `github_repository_dependabot_security_updates` are ForceNew on the
  repository name, so the first plan after a rename replaces them. The effect
  is transient: Dependabot security updates are briefly toggled off and on,
  and deploy keys are re-created with new IDs (same keys). A mitigation is
  deferred to a later release.
- `forget` first needs GitHub to show the repository gone: `GET
  /repos/<owner>/<repo>` and `GET /repositories/<id>` (the ID from the state)
  must each be 404 or resolve to another owner; a state without a repository
  ID is refused. One case has no ID to check: a create that GitHub carried
  out, but whose apply failed before the repository was read back, leaves
  it tainted in state with no repository ID (in provider 6.13.0 the
  resource ID is set to the name right after the create call, and
  `repo_id` only when the repository is read back). Such a state is
  refused by default, because only the name can be checked and a token
  that cannot see a private repository also gets 404 for it.
  `--tainted-no-id` accepts it when every instance of the repository in
  state is tainted and has no ID: the name must still be 404 or resolve to
  another owner. The flag does not apply to a state that is not tainted,
  and `--reason moved` refuses it. It then copies the state to
  `<prefix>/forgotten/<repo>-<date>.tfstate` and empties the original. The
  tombstone `forgotten/<repo>.yaml` records `forgotten_on`, `reason`,
  `new_location`, `state_key` (the copy) and `original_key` (the emptied
  object). `repos/<repo>.yaml`, its plan and its `unsupported.txt` lines are
  removed, and so is `dependabot/<repo>.yaml`, whose deletion is staged with
  `git rm --cached` inside a work tree. A legacy `repositories.<repo>` entry in
  `dependabot-policy.yaml` is left alone.

- `forget --reason moved` is for a repository whose visibility was flipped
  out of this config repo's `repos.visibility`: instead of the two "gone"
  checks, the repository must still resolve under this owner with a live
  visibility outside the scope (it is refused in scope `all`). In scope
  `public` it writes no tombstone and no `forgotten/` state copy.

Original state objects are emptied, never deleted. Deleting an emptied
object from the bucket (or file from the state branch) is a manual step for
the operator.

Deleting `repos/<name>.yaml` by hand does not retire a repository: nothing
would manage it any more, and its state would stay behind unseen. With
`state.mode: git`, `plan-all` (whatever `--only` names) and `plan --repo
<name>` therefore fail before planning anything when `.state/` holds a
`repos/<name>.tfstate` with a managed resource and no repo file names it
(compared case-insensitively): `repos/<name>: state exists but
repos/<name>.yaml is gone; restore the file, then: …` with the way on
(`archived: true`, `rename` or `forget`; both start from the repo file).
The states `rename` and `forget` empty, and states with only data sources,
pass. A state that cannot be read fails the run as well. With
`state.mode: s3` there is no such check: the engine reaches the bucket only
through OpenTofu's backend, which cannot list keys.

### Repositories are archived, never deleted

github-yaml never deletes a repository, and never applies a plan that
would:

- The repository module sets `archive_on_destroy = true` on every
  repository, archived or not, fork or not. Provider 6.13.0 makes the
  argument optional; unset, its default is `false`, and a destroy deletes
  the repository. Set, a destroy archives it instead.
- A plan that deletes or replaces a repository fails its stack, so neither
  `apply` nor CI applies it, under `ci.unsafe` `hold` and `auto`
  ([Plan classification](#plan-classification-adopt-clean)).
- With `state.mode: git`, deleting `repos/<name>.yaml` fails the next plan:
  `repos/<name>: state exists but repos/<name>.yaml is gone; restore the
  file, then: …` ([State moves](#state-moves)).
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

## Visibility scope

`repos.visibility: public` or `private` splits one owner over two config
repos. `validate` refuses a repo file whose effective visibility is outside
the scope, and listing, export, adoption and preflight skip out-of-scope
repositories. A `public` config repo lists repositories with
`/users/{owner}/repos`, so private names are never fetched, prints counts
instead of out-of-scope names, keeps `unsupported.txt` in the state
repository, and forces `--log summary` when `CI=true`. Flipping a
repository's visibility moves it between the two (config repo runbook "Flip
a repository's visibility").

## State in git

With `state.mode: git`, each stack's state is a file on a branch of a git
repository; there is no backend service.

- Location, from the environment: `GITHUB_YAML_STATE_REPO` (owner/name;
  unset means the config repository itself, from `GITHUB_REPOSITORY` or the
  `origin` remote), `GITHUB_YAML_STATE_BRANCH` (default `tfstate`) and
  `GITHUB_YAML_STATE_PATH` (default `.`). The scaffolded workflows set
  neither, so an override reaches CI only when both workflows set it too
  (the key rotation's history purge pushes to the same
  `GITHUB_YAML_STATE_BRANCH`). In every scope the state repository must be
  private: one whose live visibility is public, or that the token cannot
  read, is refused. A `public` config repo requires
  `GITHUB_YAML_STATE_REPO` and refuses one that is the config repository,
  and refuses to run when it cannot tell the config repository
  (no `GITHUB_REPOSITORY` and no parsable `origin` remote); no error prints
  its name. Every push, `state push` included, checks the state repository
  first.
- Before `init` the engine clones the branch into the git-ignored `.state/`
  (mode `0700`); a missing branch is started as an orphan with a README and a
  `.gitignore`, pushed with the first state write. Git runs quiet with no credential helper, and the token from
  `GITHUB_TOKEN` reaches it only as an HTTP header in its environment.
- A command that wrote state commits only the `*.tfstate` files it changed
  (and, in scope `public`, `unsupported.txt`) in one `state: <stacks>
  (<config-repo>@<sha>)` commit, on success and on failure, then pushes,
  rebasing and retrying up to 3 times on a non-fast-forward. It never
  force-pushes. A conflict on the same file is `state moved`; a failed push
  is `state not pushed`, and `state push` pushes the kept commit later.
- `plan` records each stack's state blob in `.plans/state-blobs.json`;
  `apply` and `apply-all` refuse a stack whose state file changed since
  (`state moved since plan: repos/<r>`) before any write.
- Locking is the CI concurrency group `state` plus that check. OpenTofu's
  local lock on a state file is held only while its process runs.
  `--lock-timeout` and `backend.lock` matter for S3 only.

## Encryption

Git mode always encrypts state and plans; S3 mode does when
`GITHUB_YAML_STATE_KEY` is set, and on S3 it can be set only before the
first apply. Encryption is enforced with no `unencrypted` fallback method,
so OpenTofu refuses S3 state already written in plaintext and every plan
fails until the key is unset: there is no plaintext-to-encrypted migration,
and an S3 config repo that has applied without the key (every v0.1 one)
leaves it unset. The key is `<key-id>:<passphrase>` (`key-id`
matches `^[a-z][a-z0-9-]{0,31}$`: a lower-case letter first, since OpenTofu reads it as an identifier; the passphrase has at least 32 characters and
holds neither `${` nor `%{`, which OpenTofu would read as a template). The
engine builds `TF_ENCRYPTION` from it for every `tofu` child, with `pbkdf2`
key derivation and `aes_gcm`, `enforced = true` for state and plan, and the
key provider and method named after `key-id`. No key material is in any file
or argument. A malformed key fails with `state key: …` before any OpenTofu
call; a wrong one with "cannot decrypt state with key `<id>`". The
passphrase is never printed.

`rekey` rotates the key: with `GITHUB_YAML_STATE_KEY_NEXT` primary and the
current key as fallback it pulls each `*.tfstate` (stacks and `forgotten/`)
and pushes it back with the serial raised by one, then reopens every file
with the next key alone; one `state: rekey` commit. A state file another
run pushed during the rekey was not rekeyed: `rekey` then fails after its
push, and is run again. It refuses a next key
with the current key's id, and a `.state/` clone that holds commits the
remote lacks (run `state push` first). The owner then makes the next key the current
one. If `failed` is not 0, the files that did rekey are already pushed: do not
swap the keys; fix the cause and run `rekey` again until `failed=0` (it reads
with the next key first and falls back to the current one).

## CI

For a user config repo in git mode, `init` writes thin callers
(`.github/workflows/github-as-code.yml`, `rotate-state-key.yml` and
`adopt.yml`, in every scope) of the engine's reusable workflows
`.github/workflows/ghyaml-plan-apply.yml`, `ghyaml-rotate.yml` and
`ghyaml-adopt.yml`, each pinned to the commit of the engine release in the
config repo's `go.mod`. `upgrade` owns the callers and re-renders them from
`ci:` in `github-yaml.yaml` (`ci.runner`: the runner the jobs use,
`ubuntu-latest` or a self-hosted label set, in scope `public` a
GitHub-hosted Ubuntu label only; `ci.watch`: workflows of the owner's other
repositories, as `<repo>/<file>.yml`, that the drift run checks for being
disabled; `ci.unsafe`: `hold` or `auto`, rendered as the caller's
`unsafe: auto` for `auto`). For an organization config repo in git mode with `ci.runner`
set (scope `private` or `all`), `init` and `upgrade` write the same three
callers, which pass `kind: org` and the GitHub App secrets each needs
([docs/ci.md](docs/ci.md#organizations)). The
reference, with inputs, secrets, the gating table and the adopt flow, is
[docs/ci.md](docs/ci.md). Every action
is pinned by commit SHA; no workflow uses `pull_request_target`,
`secrets: inherit` or `GH_TOKEN`. Each workflow's runs wait
for earlier runs on the same ref (group `<workflow>-<ref>`), and the two
state-writing jobs, apply and rekey, share the job concurrency group
`state`; plans stay out of it. Actions secrets `GHYAML_READ_TOKEN`,
`GHYAML_WRITE_TOKEN` (an environment secret of the apply environments),
`GHYAML_STATE_KEY`, `GHYAML_STATE_KEY_NEXT` and, in scope `public`,
`GHYAML_STATE_REPO` are mapped onto `GITHUB_TOKEN` and the
`GITHUB_YAML_STATE_*` variables (GitHub refuses secret names that start with
`GITHUB_`).

To have the engine open its own upgrade pull requests (`go.mod`, config
files and callers together), set `ci.engine_updates: updatecli` and run
upgrade. See [Engine updates](docs/ci.md#engine-updates).

Both tokens are fine-grained PATs. Repository permissions, from GitHub's
"Permissions required for fine-grained personal access tokens"
(<https://docs.github.com/en/rest/authentication/permissions-required-for-fine-grained-personal-access-tokens>,
read 2026-11-29) for the REST endpoints the engine calls, and "Managing your
personal access tokens" for git push (Contents write):

| Permission | read PAT | write PAT | For |
|---|---|---|---|
| Metadata | read | read | repositories, collaborators, rulesets, private vulnerability reporting |
| Administration | read | read and write | repository settings, branch protection, rulesets, collaborators and invitations, deploy keys, environments, Actions permissions, fork pull request approval, vulnerability alerts, Dependabot security updates, code scanning default setup |
| Actions | read | read | environments and their deployment branch policies |
| Contents | read and write (GitHub shows merge settings only to contents:write) | read and write | merge settings (`GET /repos/{owner}/{repo}` returns them only with Contents read and write), the state branch (the write PAT pushes it; in scope `public` the read PAT pushes the unsupported baseline that `adopt.yml` exports), `.github/dependabot.yml` |
| Issues (or Pull requests) | read | read and write | labels |
| Pages | read (only when a repository sets pages) | read and write (only when a repository sets pages) | GitHub Pages sites |
| Variables | read | read and write | Actions variables |

The plan token needs Contents read and write, although the plan job writes
nothing: GitHub's "Get a repository" returns the merge settings
(`allow_squash_merge` and the rest) only to a token with Contents read and
write (<https://docs.github.com/en/rest/repos/repos#get-a-repository>). With
Contents read only, every plan reads them as unset and plans an update of
every non-archived repository, so the CI plan shows changes and the daily
drift run fails (an apply re-sends the values GitHub already has, which is
harmless); preflight fails such a plan first (see [Preflight](#preflight)). The cost: the read PAT can push to every
repository in its selection. Only the owner's own pull requests and pushes
get the secret (fork pull requests are refused, Dependabot gets no secrets,
and the preflight refuses other collaborators), so the added risk is a
stolen token or a bad change in the owner's own pull request.

In scope `public`, `adopt.yml` keeps the unsupported baseline in the state
repository: `export --no-push` commits it in the state clone, and once the
plan is adopt-clean `state push --baseline-only` pushes it with the read
PAT, from a job without an environment. So, in scope `public`, the read
PAT's selection must include the state repository with Contents read and
write ([docs/ci.md](docs/ci.md#adopt)).

Neither PAT needs Secrets or Webhooks: the CI adopt job runs `export` with
the READ PAT, and what that token cannot read (Actions secret names,
webhooks) is recorded as `unreadable`, never as a change (`export
--check-unsupported` treats it as unknown and prints `not readable, not
compared` for it). The scaffolded Taskfile runs
`export` with the operator's gh token as `GH_TOKEN`, which the CLI prefers
over `GITHUB_TOKEN`.

A repository the plan creates is not in either PAT's selection when the
PATs are limited to selected repositories: GitHub does not add a
repository a fine-grained token creates to that token's selection. The
apply that creates it then fails after the create, leaving the repository
on GitHub without the rest of its settings and its state entry tainted;
the next plan's preflight reports that the token cannot see its merge
settings. Once the repository exists, add it to the selection of both
PATs, then run `untaint --repo R` and plan again ("A create that failed
part-way" under [Plan classification](#plan-classification-adopt-clean)).
A PAT with access to all repositories needs no such step.

A missing permission fails the call with 403, possibly after an apply has
begun writing, and GitHub names the permission it wanted in the response
header `X-Accepted-GitHub-Permissions`. A missing Contents write on the plan
token is the exception: GitHub answers 200 without the merge settings.

- A preflight fails unless a pull request comes from the same repository, a
  run started by hand was started by the owner, the engine version in
  `go.mod` matches the workflow's `ENGINE_VERSION`, every secret is set, and
  the repository has no collaborator besides its owner. The collaborator
  check calls "List repository collaborators" with the workflow's own
  `GITHUB_TOKEN`, not the read PAT: GitHub lists that endpoint under the
  "Metadata" repository permission (read) for installation access tokens
  ([Permissions required for GitHub Apps](https://docs.github.com/en/rest/authentication/permissions-required-for-github-apps?apiVersion=2022-11-28#repository-permissions-for-metadata)),
  and `GITHUB_TOKEN` is one. The read PAT still needs the config repository
  in its selection where the plan reads it: the state branch in scope
  `private` or `all`, and its stack when `repos/` manages it. In a public
  repository the preflight of plan-apply and rotate also reads the
  environment `apply-review` with the read PAT and fails unless it exists
  and has a required reviewer, since an unsafe plan or a state key rotation
  would otherwise run unreviewed ([docs/ci.md](docs/ci.md#gating)).
  Dependabot runs only validate.
- The plan job runs `plan-all --secrets env --log summary --classify` with
  the read token (a pull request plans only the stacks that `changed
  --base HEAD^1` lists for its files; pushes, dispatches and the daily run
  plan every stack) and outputs whether any stack changes, whether any is
  `class=unsafe`, and the plan digest: the `# digest: sha256:<hex>` line
  `plan-all` writes last in `.plans/summary.txt`, a hash of the summary's
  stack lines, of `changes.txt` (each change's address, action and a
  redacted hash of its new values) and of the state it planned against,
  so two plans with equal counts but different changes differ.
- The apply job (`main` only) runs in environment `apply` for a safe plan;
  an unsafe one needs environment `apply-review` (a public repository) or,
  in a private one, a `workflow_dispatch` from `main` with `approve_digest`
  set to the digest the held run printed (the owner reads the plan first;
  `task plan-all -- --classify` prints the same value on stdout, as
  `digest: sha256:<hex>`, when the tree and the state match what CI
  planned), unless `ci.unsafe: auto` applies it on merge in environment
  `apply`, like a safe plan (kind user: only when the owner pushed or
  merged, and re-ran it if re-run; otherwise it is held). Where the scope
  and the repository are both not public, a run's first apply unpacks the
  plans the plan job saved (sealed with the state key, refused unless
  their digest is the plan job's); in scope `public`, in a public
  repository, or on a re-run of apply alone it plans again and refuses
  when the digest differs from the plan job's
  ([docs/ci.md](docs/ci.md#one-plan-per-run)). Either way it refuses a
  digest other than the approved one, runs `apply-all` with the write token,
  and always runs `state push`; if that fails, it uploads the encrypted
  state files as the artifact `encrypted-state` (7 days), except in scope
  `public` or when the repository is public, since a public repository's
  artifacts are public: there it uploads nothing and points to the runbook
  entry "After exit 75".
- A daily run plans with `--require no-changes` and never applies; with
  `ci.watch` it also runs `watch-workflows` and fails when a watched
  workflow is disabled (a public repository's scheduled workflows stop
  after 60 days without activity, see
  [docs/ci.md](docs/ci.md#drift-and-disabled-schedules); re-enable it in the
  Actions tab).
- `adopt.yml`, dispatched from `main` by the owner (for an organization, an
  organization owner) with repository names or `missing`, checks the names
  (`adopt-check`), exports them with the read token, plans them with
  `plan-all --only <names> --require adopt-clean --classify` (an
  organization also plans its own stack, which must have no changes), and
  opens a pull request as `github-actions[bot]` with the files and the plan
  summary from a separate job that holds only a write `GITHUB_TOKEN`.
  GitHub holds that pull request's CI until the owner (an organization
  owner) selects "Approve workflows to run". In scope `public` the logs and
  step summary carry names and counts, not attribute values; the artifact
  and pull request carry the adopted repositories' `repos/*.yaml`, which
  merging publishes anyway, and the unsupported baseline goes to the state
  repository only.
- `rotate-state-key.yml` runs only from a `workflow_dispatch` on `main`
  (since v0.5.0, both kinds); `rekey` runs in environment `apply` (in a
  public repository `apply-review`) with the write credential.
- GitHub keeps one pending run or job per concurrency group and cancels the
  older pending one when a newer one queues (`cancel-in-progress: false`
  protects only the running one). A pending push-to-main run replaced by a
  newer push is applied by it; one replaced by a scheduled run is not, so it
  is re-run with `gh workflow run github-as-code.yml`, and the daily drift
  run fails on the unapplied change until then. A cancelled pending apply
  or rekey job is re-run the same way.

`--classify` ends each stack's summary line in `class=safe` or
`class=unsafe(<reasons>)`. Unsafe: a delete, replace or forget; a shrinking
label set; a ruleset removed or its enforcement lowered, or, while it stays
active, a rule removed or loosened, a condition narrowed or a bypass actor
added (`ruleset-weakened`, for repository and organization rulesets); an
active organization ruleset whose repository selection may now leave out a
repository it held: a property value or name pattern removed from
`include`, one added to `exclude`, `protected` changed, the selector
switched, or a property condition added or removed (`ruleset-narrowed`;
adding a value or pattern to `include` is safe); an active ruleset whose
bypass actors the plan's token cannot read and that changes more than them
without loosening anything else, which includes undoing a rename made on
GitHub (`ruleset-bypass-unreadable`: the plan cannot show whether a bypass
actor is added; see [docs/ci.md](docs/ci.md#organizations)); a branch protection loosened in place: a
required setting turned off, deletions or force pushes allowed, fewer
required approvals, a status check or review block removed, any other
protection field changed (`protection-weakened`); `archived` turned on; a
visibility change; a collaborator removed; an organization member made
admin, a team member made maintainer, or a collaborator or team raised to
`maintain`, `admin` or a custom role, creates included, so a new
repository whose access grants `admin` or `maintain` is held for review
(`permission-raised`); a `community` value made looser; Dependabot alerts
turned off (`alerts-disabled`: an update of
`github_repository_vulnerability_alerts` whose `enabled` was true, an
import included, or a create of it whose `enabled` is not true, unless the
plan creates the repository too); a custom property definition updated in
a way that can change or clear repository values or who may set them:
`value_type`, `required`, `default_value` or `values_editable_by` changed,
or an allowed value removed (`property-changed`; adding an allowed value or
changing the description is safe; a `value_type` change is normally
planned as a replace, which is `replace`); a repository's custom property
value changed, or set on a repository the plan does not create (also
`property-changed`: a value decides which organization rulesets select the
repository and its `repo_property_<name>` OIDC claims; a value set on a
new repository, or imported unchanged, is safe); a repository's custom
property value cleared by the API step because the YAML does not set it
(`property-cleared`); a custom property removed from the organization's
OIDC inclusion list, or any create, update or delete of its OIDC subject
template (`oidc-claims-changed`; a create replaces GitHub's default `sub`;
adding an inclusion is safe, and removing `oidc.subject_claims`, which
forgets the template, is `forget`); any change to the config repository or the state repository,
renaming either included. Plans
are never removed for being unsafe.

## Limits

GitHub REST and GraphQL limits, 5xx and network errors, and state-store
errors are logged at once, waited out and retried within one bounded budget.
A write that may have half-happened is never retried.

### The CLI's own GitHub requests

Preflight and the other read-only checks go through one client per
invocation. Before every request it waits on a shared gate; a rate limit
blocks that gate for every request at once.

| Response | Kind | Action |
|---|---|---|
| 401 | — | no retry; the error adds `(token rejected; it may be expired or revoked)` |
| 403 or 429 with `Retry-After` | `retry-after` | shared block for `Retry-After` (0 becomes 1 s) |
| 403 or 429 with `X-RateLimit-Remaining: 0` | `primary` | shared block until `X-RateLimit-Reset` + 1 s |
| 403 or 429 whose body says `secondary rate limit`, or a bare 429 | `secondary` | shared block for 60 s, doubling per repeat of the request, capped at 15 min |
| GraphQL 200 or 403 with `errors` and `RATE_LIMITED` or `X-RateLimit-Remaining: 0` | `primary` | shared block until the reset + 1 s (60 s without a reset header) |
| GraphQL 200 or 403 with `errors` and `Retry-After` or a secondary-limit message | `secondary` | `Retry-After`, else 60 s doubling to 15 min |
| 500, 502, 503, 504, or a network error | `5xx <code>` / `network` | this request only: 2 s, 4 s, 8 s … capped at 2 min, ±20 % jitter, at most 10 attempts |
| anything else, including a 403 with no rate-limit signal | — | no retry |

A single wait longer than 65 min fails at once (`rate limited; would wait
<d>, limit 1h5m0s`), and so does a wait the budget cannot pay
(`gave up after <n> retries, waited <d>`). Log lines, on stderr, prefixed
`github-yaml: `:

- `rate limited (<kind>) on <METHOD> <path>: waiting <d> until <HH:MM:SS>Z (retry <k>, waited <total> so far)`
- `transient error (<kind>) on <METHOD> <path>: retrying in <d> (attempt <k>/10)`
- `resumed <METHOD> <path> after <d>`

No token, header value or body other than the status line is ever logged.

### OpenTofu children

Both roots pin the provider's `legacy_client = true` (the provider default,
and the client every proof ran on) and `max_retries = 3`. That client waits
out primary and secondary limits itself; with `TF_LOG_PROVIDER=WARN` each of
its waits is shown as `stack <name>: provider waiting on GitHub: <text>`.
While a `tofu` child runs longer than 2 min, `stack <name>: tofu
<op> still running after <d> (the provider may be waiting out a GitHub rate
limit)` is printed every 2 min, so a long wait never looks like a hang.
Every stack also prints `stack <name>: started` and `stack <name>: done
(<summary line>) in <d> [<phases>; <n> engine API calls]`. The phases show
where the time went; one that rounds to 0s is left out:

- `lookup`: the engine's own GitHub reads;
- `init`, `state`, `plan`, `show`: `tofu init`, `state pull`, `plan`, `show`;
- `replan`: the second plan of a stack whose ruleset bypass actors the token
  cannot read, with its `show` calls;
- `wait`: rate-limit waits and the back-off before a retry of the engine. A
  wait inside the provider counts as `plan`;
- `other`: the rest.

`engine API calls` are the requests the engine sent while planning that
stack, retries included. OpenTofu's own requests are not among them: the
engine cannot see them per stack.

When an `init`, `plan` or `apply` fails, its output is matched against known
errors (lines with a log-level tag such as `[WARN]` are ignored) and only the
failed command is rerun:

- a provider rate limit (`API rate limit exceeded`, `secondary rate limit`,
  `primary rate limit reached`): wait the stated reset (`[rate reset in …]` or
  `wait until …`) + 5 s, else 60 s doubling to 15 min, on a gate that holds
  every job before its next `tofu plan` or `apply`. It is bounded only by
  the budget and the 65 min single-wait cap. Line: `stack <name>: tofu
  <op> hit <marker>; waiting <d> then retrying (retry <k>)`.
- a transient error (REST or GraphQL 5xx, network errors, S3 `5xx` or
  `SlowDown` from the state store, provider install errors in `init`): 10 s
  doubling to 2 min, at most `--max-attempts` attempts. Line: `… (attempt
  <k>/<max>)`; after the last, `failed after <n> attempts on <marker>`.

The S3 backend also gets `-backend-config=max_retries=10`, and every plan and
apply carries `-lock-timeout=<--lock-timeout>`. In git mode a failed push of
the state branch is never retried beyond the rebase loop: it is `state not
pushed`.

### Flags

`plan`, `refresh`, `plan-all`, `apply` and `apply-all` take:

- `--retry-budget` (default `2h`): the wall-clock time one invocation may
  spend blocked on limits, shared by every stack and by the CLI's requests;
  `0` fails fast (no wait, no retry of any kind);
- `--max-attempts` (default `6`): attempts per tofu call on transient
  errors (rate-limit waits do not count);
- `--lock-timeout` (default `5m`): passed to every plan and apply; it only
  has an effect with `backend.lock: true` (S3 state);
- `--log full|summary` (default `full`; also on `unmanaged`): `summary`
  prints stack names, counts, class and gate results only, never OpenTofu
  output, plan text or attribute values (a visibility change warns as
  `visibility-change (<n> stack(s))`, without the repository). It is forced
  in a `public` config repo when `CI=true`;
- `plan` and `plan-all` also take `--classify` (see [CI](#ci)).

`plan`, `apply`, `refresh`, `plan-all`, `apply-all`, `rename`, `forget`,
`untaint`, `state push`, `rekey` and `watch-workflows` take `--secrets op|env` (see
[1Password](#1password)).

`plan-all` ends `.plans/summary.txt` with `# retries: <n>, waited: <d>` and,
as its last line, `# digest: sha256:<hex>` (see [CI](#ci)); on stdout it
prints `retries: <n>, waited: <d>` and then `digest: sha256:<hex>`, the same
value. Two lines come before them, on stdout only:

- `phases: <phases>; <n> engine API calls (stacks: <s>, jobs: <j>)`: the sum
  over the stacks, so more than the run's own time with several jobs. It
  starts with `preflight`, the checks made for one stack after another
  before any is planned, whose requests no stack's own line counts;
- `API budget used: about <n> of <limit>`: how far GitHub's hourly REST
  counter for the token moved during the run, OpenTofu's requests included.
  It is approximate: anything else on the same token or App counts too, and
  GraphQL and the Dependabot App have budgets of their own. It is `unknown`
  when GitHub did not report the counter or the hourly limit reset during the
  run. For an organization planned with a personal token it covers the
  engine's requests only and says so.

### Exit 75

The CLI exits 0 on success; 1 on findings (`validate` problems, an unmanaged `dependabot` preview,
repositories `unmanaged` lists, `changed` refusing a diff, `export
--check`/`--check-unsupported` differences, a failed `--require` gate, `new`
on an existing repo, a hand-edited managed file that `upgrade` left alone, a
name `adopt-check` refuses, a staged change `update-check` does not accept,
a workflow `watch-workflows` finds not active,
`rekey` with `failed=` not 0, and every `plans pack` or `plans unpack` failure
once its flags and the config load: no or a wrong state key, a damaged
bundle, another plan digest or config directory, a `.plans` that is not
empty, a file it cannot read or write); 2 on a usage or runtime error (an unknown
flag included); 75 on a temporary failure. `-h` or `--help`, on its own or
after any command, prints the usage on stdout and exits 0. When `plan-all`
hits
several errors, the code is 1 if any `--require` gate failed (a gate failure
wins over 2 and 75); else 75 if every error is temporary; else 2. The two
temporary failures are told apart by their stderr line (prefixed
`github-yaml: `):

- `stopped mid-way`: a retryable error after the apply had begun writing
  (`Creating...`, `Modifying...`, `Destroying...` or `Importing...`). GitHub
  may be partly changed, so it is never retried and the stack's plan is
  deleted. Single stack: `task plan -- --repo X`, then (owner go)
  `task apply -- --repo X`. Batch: `task plan-all`, then (owner go)
  `task apply-all`.
- `state locked by another run`: `Error acquiring the state lock`, never
  retried; nothing was changed. In git mode another github-yaml run on this
  machine holds the lock: wait for it to end and rerun the same command;
  never remove the lock by hand. OpenTofu's lock on a local state file is
  held only while its process runs. With S3 state, if no other run is
  active, the owner runs `tofu force-unlock <ID>` for that stack; the CLI
  never runs it. The config repo runbook covers both modes under "After
  exit 75".

In git mode, `state not pushed` means GitHub was changed and the
state commit is kept in `.state/`: run `state push` before anything else.

go-task reports 201 for any failing command: read the stderr line, or run
`task -x …` to get the CLI's own exit code
([go-task exit codes](https://taskfile.dev/docs/reference/cli#exit-codes)).

### 1Password

Each invocation runs one interactive `op run`. Its failures (a denied
authorization or a timeout) need the owner, and a retry would only raise
another prompt, so they are never retried: `op`'s stderr is passed through
and the command fails once. When `op` cannot start (it is not installed
or not on `PATH`), the CLI prints `<command>: runner: op run could not
start: <cause>` with the hint to install the 1Password CLI (`op`) or pass
`--secrets env`; when `op` exits before github-yaml runs inside it (a
denied authorization, a bad `op://` reference), it prints `op run failed
before github-yaml started` with the hint to fix the `op` error printed
above it or pass `--secrets env`. Both exit 2, a runtime error, whatever
`op`'s own exit code (1 would read as findings).

`--secrets env` (the default when `CI=true` and the env file is absent)
takes the credentials from the environment instead and never runs `op`. CI
uses it.

## Status

The latest release is on the [releases
page](https://github.com/TohaUA/github-yaml/releases). v0.4 adds CI for
organization config repos (state mode git); v0.3 moved config-repo CI into
reusable workflows that `upgrade` owns, with digest-bound approval of unsafe
plans and CI adoption for user config repos; v0.2 runs OpenTofu and adds
encrypted git state, the CI scaffold and visibility scope; v0.1 ran Terraform
with S3 state only. Before 1.0 a minor release may rename or remove
keys and ships the migrations for it (see [Releases](#releases)). S3 state
locking and the empty-state push behind `rename` and `forget` are proven on the
local backend only, not on the S3 store. Keep `backend.lock` off and run one
operator at a time.

What comes next is in [ROADMAP.md](ROADMAP.md).

## Releases

See [docs/upgrading.md](docs/upgrading.md) for what each release type may
change and how to update.

## No owner-specific data here

This repository holds no owner names, endpoints, logins or secrets. Test
fixtures use synthetic values only; the list is in
[CONTRIBUTING.md](CONTRIBUTING.md#no-owner-specific-data).
`scripts/check-no-owner-data.sh` enforces this in CI, over the working tree
and every commit. The terms it looks for are the Actions secret
`OWNER_DATA_PATTERN` (an extended regular expression, matched
case-insensitively), never a file here; without it the script exits 2. A pull
request from a fork and a Dependabot run do not get the secret and skip the
check; the push to
`main` after its merge runs it. Locally:
`OWNER_DATA_PATTERN='<regex>' scripts/check-no-owner-data.sh --history`.

## License

MIT
