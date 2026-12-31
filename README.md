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
  run `op` (see [1Password](docs/reference/config-repo.md#1password)).
- Optional: `afplay` (macOS), for `GITHUB_YAML_SOUND=1`.

Besides the tools, a user config repo in git state mode (what `init`
writes) needs:

- A GitHub repository for the config repo, created on GitHub and set as the
  `origin` remote of the local clone; CI runs from it. The state branch
  (`tfstate`) is pushed to it, unless `GITHUB_YAML_STATE_REPO` names another
  repository (required in scope `public`). The state repository must exist
  and be private: the engine refuses a public one, or one the token cannot
  read, before any state is read (see [State in git](docs/reference/state.md#state-in-git)).
- A write PAT: a fine-grained personal access token that `op.env`'s
  `GITHUB_TOKEN` line references; local plans and applies use it. In CI it
  is the environment secret `GHYAML_WRITE_TOKEN`. Its permissions are in
  [CI](#ci).
- For CI, a second, read PAT: the repository secret `GHYAML_READ_TOKEN`,
  which the plan, drift and adopt jobs use.
- A state key, `GITHUB_YAML_STATE_KEY` (locally) and `GHYAML_STATE_KEY` (CI):
  `<key-id>:<passphrase>`, see [Encryption](docs/reference/state.md#encryption).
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
| `state.mode` | no | `git` (encrypted state files on a git branch, see [State in git](docs/reference/state.md#state-in-git)) or `s3`; absent means `s3`, so a v0.1 config repo is unchanged. `init` writes `git` |
| `repos.visibility` | no | `public`, `private` or `all` (default): the repositories this config repo manages, by live visibility (see [Visibility scope](#visibility-scope)). `public` needs `state.mode: git` (the state lives in a separate private repository); with S3 state the config is refused at load (since v0.3.0; v0.2.x only warned) |
| `repos.self` | no | names of other config and state repositories of the owner that this config repo manages; `--classify` marks any change to one `unsafe(self)`, as it does for this config repo (`GITHUB_REPOSITORY`) and its state repository. Refused with `repos.visibility: public`, where the state repository name stays secret |
| `backend.bucket` | s3 only | S3 state bucket |
| `backend.endpoint` | s3 only | S3 endpoint URL |
| `backend.region` | s3 only | S3 region |
| `backend.key_prefix` | s3 only | state key prefix, no leading or trailing `/` |
| `backend.lock` | no | S3 state locking (`use_lockfile`); default `false`, see [State locking](docs/reference/planning.md#plan-all-and-apply-all) |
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
| `untaint --repo R` | clear the taint a create that failed part-way left on the repository in state, once GitHub shows it under this owner (see [Plan classification](docs/reference/planning.md#plan-classification-adopt-clean), "A create that failed part-way"); refuses, changing nothing, otherwise |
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

- [Export](docs/reference/export.md): what `export` writes, what it reports,
  and how each organization setting is read.
- [Organization features](docs/reference/organization-features.md): custom
  properties, organization rulesets and Actions OIDC claims, each opt-in.
- [The config repository](docs/reference/config-repo.md): what `init` and
  `upgrade` write, and the 1Password prompt.

## Running OpenTofu

- [How it works](docs/explanation/how-it-works.md): the one `op run`, the
  embedded modules, the environment of `tofu`, and why no repository is ever
  deleted.
- [Planning and applying](docs/reference/planning.md): `plan-all` and
  `apply-all`, preflight, import resolution, plan classification and gates.
- [State](docs/reference/state.md#state-moves): how `rename` and `forget`
  move state.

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

See [State](docs/reference/state.md#state-in-git).

## Encryption

See [State](docs/reference/state.md#encryption).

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
harmless); preflight fails such a plan first (see [Preflight](docs/reference/planning.md#preflight)). The cost: the read PAT can push to every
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
part-way" under [Plan classification](docs/reference/planning.md#plan-classification-adopt-clean)).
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

See [Limits, retries and run flags](docs/reference/limits.md): rate limits, retries,
the flags of a run, and what exit 75 means.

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
