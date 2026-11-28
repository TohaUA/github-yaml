# github-yaml

A CLI that manages GitHub repositories and organisations from YAML files.
It embeds its own Terraform modules and JSON Schemas, so the CLI, the
Terraform code, the provider lock and the schemas are versioned together.

Your configuration lives in a separate repository of YAML files (your config
repo). That repo contains no Terraform; this engine owns all of it.

## Use

Pin the engine as a Go tool in your config repo, then run it from the repo
root:

```sh
go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@<version>
go tool github-yaml <command>
```

## Commands

| Command | Does |
|---|---|
| `validate` | schema-check every YAML file, plus the YAML restrictions |
| `plan --repo R` / `plan --org` | validate, preflight, then init and plan one stack |
| `apply --repo R` / `apply --org` | apply the saved plan file; refuses without one |
| `plan-all` / `apply-all` | every repo then the org |
| `changed --base REF` | JSON list of stacks a git diff touches |
| `unmanaged` | repos on GitHub without a YAML file |
| `export` | live GitHub to YAML plus imports |
| `rename --from A --to B` | move a repo's state and YAML to a new name |
| `forget --repo R` | retire a repo that left this owner |
| `init` | scaffold a new config repo |
| `upgrade` | run YAML migrations to the running engine version |
| `version` | engine version from Go build info |

## Export, init and upgrade

`export` only reads GitHub: REST `GET` requests, plus read-only GraphQL queries for classic branch protection rules (keyed by pattern, so `release/*` is one entry) and direct team members (token from `GH_TOKEN`, else
`GITHUB_TOKEN`; the scaffolded Taskfile passes `gh auth token`). It never
reads a secret value.

- `export --repo R` writes `repos/R.yaml` and `imports/R.json`; plain
  `export` does that for every repository the owner has.
- `export --org --protected-admins a,b` writes `org/{org,members,teams,runner-groups}.yaml`
  and `imports/org.json`. Each protected admin must be an org admin.
- Each run prints `unsupported: <stack>: <item>` for live settings the YAML
  contract cannot express (webhooks, Actions secrets, org rulesets, custom
  properties, unmodeled ruleset rules, environment reviewers, the built-in
  `Default` runner group when it is not at GitHub's defaults, settings the
  token cannot read, and so on). Settle each before the first apply.
- Every value is the one the provider reads back, so an adoption plan is
  import-only. Archived repositories omit `merge`, `features.downloads` and
  `allow_forking`, which the provider does not read for them; their child
  resources are still exported. Collaborators of a personal repository are
  written as `push` (the provider requires it) and the owner is left out.
  Logins keep GitHub's casing. `pages` is always written as null (not
  managed; a live site is reported), and `security.secret_scanning*` only
  when GitHub returns both keys and no `advanced_security` (otherwise null
  and reported). A repository that now resolves under another owner
  (transferred) is an error; an empty repository is reported. `internal/export/repo.go` and `org.go` list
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

`init --owner O --kind user|org --bucket B --endpoint URL --region R
--key-prefix P` creates a config repository: `github-yaml.yaml`, `op.env`
(commented `op://<vault>/<item>/<field>` placeholders only), `defaults.yaml`,
`repos/`, `imports/`, `org/` (orgs), `.gitignore`, `Taskfile.yml`,
`README.md` and `.github/dependabot.yml`. `go.mod` and `go.sum` come from
`go mod init` and `go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@<version>`.
A build without a release version (`(devel)`) needs `--engine-version vX.Y.Z`.

`upgrade` reads the config's engine version from its `$schema` headers (they
must agree; `--from` overrides), runs the registered YAML migrations up to the
running version, then rewrites every header. v0.1.0 registers no migrations.

## Running Terraform

`plan`, `apply`, `plan-all`, `apply-all`, `rename` and `forget` run inside
exactly one `op run --env-file=<env_file> --`: unless `GITHUB_YAML_IN_OP`
is exactly `1`, the CLI re-executes itself with `GITHUB_YAML_IN_OP=1` (child process with inherited stdio, so it works
the same on every OS), and every Terraform child inherits that environment.
With `GITHUB_YAML_SOUND=1` it plays `afplay /System/Library/Sounds/Glass.aiff`
first, when `afplay` exists.

The embedded Terraform is extracted to `$XDG_CACHE_HOME/github-yaml/<version>/`
(`~/.cache` when unset); a `(devel)` build re-extracts on every run. Each
extraction is written to a temporary directory beside the target and renamed
into place, so concurrent runs never see or remove a half-written tree. The CLI
fails early when `terraform version` does not satisfy the roots'
`required_version`.

Each stack gets its own `TF_DATA_DIR` (`.terraform-data/repos/<repo>` or
`.terraform-data/org`); all stacks share `TF_PLUGIN_CACHE_DIR`
(`$XDG_CACHE_HOME/github-yaml/plugins`). The environment of every Terraform
child is also cleaned:

- `GITHUB_OWNER` and `GITHUB_ORGANIZATION` are removed (provider 6.13 prefers
  them over `owner`);
- for an organization (its org stack and its repo stacks) `GITHUB_TOKEN` and
  `GH_TOKEN` are removed and `GH_PATH=/nonexistent` is set, so only the org's
  GitHub App can authenticate;
- for a user, `GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID` and
  `GITHUB_APP_PEM_FILE` are removed (provider 6.13 reads them even without
  `app_auth`);
- `TF_CLI_ARGS`, every `TF_CLI_ARGS_<command>` and `TF_WORKSPACE` are
  removed, so nothing adds flags to or retargets the engine's commands.

`terraform version` runs with none of those credentials or overrides.

### plan-all and apply-all

`plan-all` plans every repo stack (`--jobs` at a time), then the org stack,
and writes `.plans/summary.txt`: one `<stack>: <summary line>` or
`<stack>: error: …` line per stack it attempted. A single `plan --repo R` /
`plan --org` rewrites that stack's line (appending it when plan-all did not
list the stack; with no summary yet it writes none). A failed plan, at any
step, leaves no plan file.

`apply-all` takes the stacks the summary lists, refuses when one line is an
error or one of those stacks has no saved plan, and then decides from each
plan file itself: it runs `terraform show` on every `.tfplan` with that
stack's environment and applies, one at a time, those that are not
`No changes.`, repo stacks first and the org stack last.

**State locking** with `use_lockfile` on the S3 backend is unverified; until
verified, run one operator at a time. The CLI does not pass `use_lockfile`.

### Preflight

`plan` and `plan-all` validate the tree, then make read-only GitHub calls with
`GH_TOKEN` or `GITHUB_TOKEN` (and `GITHUB_API_URL`) from the environment, before
any Terraform call:

- org stack: fails on org members, teams or runner groups (other than the
  built-in default group) that YAML does not list; names compare
  case-insensitively. Warns when `members.yaml` adds members beyond the
  org's `plan.filled_seats` of `plan.seats` (a paid seat).
- repo stack: fails when the effective visibility is `public` and either the
  effective `runner_group` is set or the repository has self-hosted runners.
  Effective = repo file key (an explicit `null` opts out), else
  `defaults.yaml` (ignored for archived repos), else `private` / none.
- warns when the token expires within 30 days.

For an organization, preflight reads GitHub with the operator's own token,
since the CLI does not mint a GitHub App token (future work). Export it before
running, e.g. `GH_TOKEN=$(env -u GITHUB_TOKEN gh auth token)`; it needs
`read:org`. The scaffolded Taskfile does this for an organization's `plan`,
`plan-all`, `forget`, `export` and `unmanaged`; a user's `plan`, `plan-all`
and `forget` keep the token from `op.env`, so the expiry warning checks the
token Terraform uses. The CLI strips `GH_TOKEN` and `GITHUB_TOKEN` from every Terraform
child of an organization, so Terraform still authenticates only as the App.

### Plan classification (`adopt-clean`)

`plan` prints the summary line and either `adopt-clean` or the paths that are
not state-only, from `terraform show -json`:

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
  `squash_merge_commit_message`, `merge_commit_title`, `merge_commit_message`);
- `terraform_data.schema` and `terraform_data.guard` are ignored.

A visibility change of an existing repository is printed as a warning.
A repo stack whose state holds a managed resource fails as `vanished: …`
when the plan creates `github_repository.this`; its plan file is removed.
That planned create is the only signal: a failed `terraform plan` is always
reported as a plan error, whatever it says (provider 6.13.0's
`data.github_repository` returns null attributes, not a 404 error, for a
missing repository). Any failure after `terraform plan` (show, JSON parsing,
the guard) removes the plan file too, so `apply` refuses. A missing state, a
state with no resources (as `forget` leaves it) and one with only data
sources count as empty. Every stack error, `vanished` included, carries the
full Terraform output of that stack.

### State moves

`rename` and `forget` move state only through Terraform: `terraform state
pull` / `state push` from a throwaway root that holds only the S3 backend.
They refuse to push onto a key that holds managed resources and pull each
write back to check it. After a verified copy, the source object is
**emptied**: a state with no resources, the same lineage and a higher serial
is pushed over it.

- `rename` copies the state to the new key and empties the old one, so a
  revived `repos/<from>.yaml` cannot give two stacks one repository. It then
  `git mv`s `repos/<from>.yaml` and `imports/<from>.json` and writes and
  stages the marker `renamed/<from>.yaml` (`to: <name>`, `renamed_on:
  <YYYY-MM-DD>`; plain YAML without a `$schema` header, like `forgotten/`).
  `changed` accepts a renamed repo file (`R… repos/a.yaml repos/b.yaml`, or
  `D repos/a.yaml` with `A repos/b.yaml`, and the moved import file) only
  when the same diff adds that marker with `to: b`; the result is stack `b`
  (plus the org for an organization). Without the marker a renamed repo file
  is an error. `validate` ignores `renamed/` and `forgotten/`.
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
  ID is refused. It then copies the state to
  `<prefix>/forgotten/<repo>-<date>.tfstate` and empties the original. The
  tombstone `forgotten/<repo>.yaml` records `state_key` (the copy) and
  `original_key` (the emptied object).

Original state objects are emptied, never deleted. Deleting an emptied
object from the bucket is a manual step for the operator.

## Releases

See [docs/upgrading.md](docs/upgrading.md) for what each release type may
change and how to update.

## No owner-specific data here

This repository is public. It holds no owner names, endpoints, logins or
secrets. Test fixtures use synthetic values only (`acme-org`, `jdoe`,
`https://s3.example.test`, `op://Vault/item/field`).
`scripts/check-no-owner-data.sh` enforces this in CI.

## License

MIT
