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
  [Tokens](docs/ci.md#tokens).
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

GitHub Actions can plan every pull request, apply on `main`, adopt
repositories, rotate the state key and check for drift every day. It needs
state mode git.

- [Set up CI](docs/how-to/set-up-ci.md): the tokens, secrets and
  environments, step by step.
- [CI for config repositories](docs/ci.md): how each workflow works, its
  inputs and secrets, and which plans wait for the owner.
- [Plan output](docs/reference/plan-output.md#what-counts-as-unsafe): what
  makes a plan unsafe.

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
