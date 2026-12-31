# CI for config repositories

Applies to a **user** config repository in **git** state mode (`init --kind
user --state git`) and to an **organization** config repository in **git**
state mode that sets `ci.runner` (`init --kind org --state git --runner
<label>`, or `ci.runner` plus `upgrade`; see
[Organizations](#organizations)). A config repository in s3 state mode, of
either kind, runs locally only.

To turn CI on, follow [Set up CI](how-to/set-up-ci.md). This page is the
reference.

## At a glance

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
([Organizations](#organizations)). Every action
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
upgrade. See [Engine updates](#engine-updates).

A run, step by step:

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
  would otherwise run unreviewed ([Gating](#gating)).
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
  ([One plan per run](#one-plan-per-run)). Either way it refuses a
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
  [Drift and disabled schedules](#drift-and-disabled-schedules); re-enable it in the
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

## Architecture

The engine repository holds four reusable workflows, triggered only by
`workflow_call`:

| Engine workflow | Called by (config repo) | Jobs |
|---|---|---|
| `.github/workflows/ghyaml-plan-apply.yml` | `.github/workflows/github-as-code.yml` (pull requests, pushes to `main`, a daily schedule, `workflow_dispatch`) | `preflight`, `plan`, `apply-skipped`, `apply` |
| `.github/workflows/ghyaml-rotate.yml` | `.github/workflows/rotate-state-key.yml` (`workflow_dispatch` on `main`; both kinds) | `preflight`, `rekey` |
| `.github/workflows/ghyaml-adopt.yml` | `.github/workflows/adopt.yml` (`workflow_dispatch` on `main`; kind user in every scope, kind org in scope `private` or `all`) | `preflight`, `export-plan`, `open-pr` |
| `.github/workflows/ghyaml-updatecli.yml` | `.github/workflows/updatecli-engine.yml` (only with `ci.engine_updates: updatecli`; a weekly schedule, `workflow_dispatch` on `main`) | `discover`, `generate`, `publish` |

In plan-apply, `plan` plans and `apply` applies what it showed.
Outside scope `public` and public repositories the plans themselves pass
from `plan` to `apply`, as an artifact sealed with the state key ([One plan
per run](#one-plan-per-run)); in scope `public` or a public repository,
and on a re-run of `apply` alone, `apply` plans again and applies only a
plan with the plan job's digest.

A pull request plans only the stacks its changed files feed: the plan job
runs `github-yaml changed --base HEAD^1` against the merge commit and passes
the result to `plan-all --only`. The summary lists only those stacks. A pull
request that touches only files no stack reads plans nothing and says so in
a notice. A diff `changed` refuses (a deleted repo file without a tombstone,
a rename without a marker) fails the job with its message. Pushes,
dispatches and the daily run still plan every stack. A change to
`dependabot/<repo>.yaml` feeds that repository's stack only; a change to
`dependabot-policy.yaml` feeds every repository stack.

Known limitation: a kind `user` pull request that only forgets a repository
(a tombstone and nothing else) feeds no stack, so it plans nothing and its
orphan check moves to the push run.

The updater is opt-in and has its own section, [Engine updates](#engine-updates).

The config repository keeps only the callers. `init` writes them and
`upgrade` owns them, together with `.github/dependabot.yml`: each managed
file starts with a `# Managed by github-yaml <version> (render sha256:…)`
header. Change `ci:` in `github-yaml.yaml` and run `go tool github-yaml
upgrade` instead of editing a caller. On each run `upgrade`:

- rewrites a managed file whose content matches its recorded hash, and
  writes one that is missing (a deleted caller comes back);
- leaves a managed file that was edited by hand, writes the new render
  beside it as `<file>.new` and exits 1. A caller cannot keep a hand edit:
  replace it with the render (`mv <file>.new <file>`) and run `upgrade`
  again. Editing the file and deleting `<file>.new` gives the same conflict
  on the next run;
- renders the same callers in every scope. Before v0.5.0 scope `public`
  had no `adopt.yml` and `upgrade` removed it there; since v0.5.0 `upgrade`
  writes it in scope `public` too (rewriting a managed one, or writing
  `adopt.yml.new` beside a hand-edited one or one without the managed
  header, exit 1).

Each caller pins its engine workflow by the commit of the engine release in
the config repository's `go.mod` (`uses: <owner>/github-yaml/.github/workflows/<file>@<sha> # <version>`).
Every engine job checks that `go tool github-yaml` (from `go.mod`) has the
same release as the workflow's `ENGINE_VERSION` (prerelease suffix dropped)
and fails otherwise: upgrade `go.mod` and the callers together with `go tool
github-yaml upgrade`.

```yaml
# github-yaml.yaml
ci:
  runner: ubuntu-latest          # or a self-hosted label set, e.g. example-runner-set
  watch: []                      # workflows the drift run checks, e.g. [other-config/github-as-code.yml]
```

A `ci.watch` entry is `<repo>/<workflow file>` (`.yml` or `.yaml`), a
repository of the same owner; an entry with the owner in front
(`<owner>/<repo>/<file>`) is refused.

With `repos.visibility: public`, `ci.runner` must be one of GitHub's hosted
Ubuntu labels: `ubuntu-latest`, `ubuntu-NN.NN` or `ubuntu-NN.NN-arm` (for
example `ubuntu-24.04-arm`). `validate`, `init --runner` and `upgrade`
refuse any other value there: a self-hosted runner must never run a public
repository's jobs. The rule compares the name only, so do not give a
self-hosted runner set one of those names. In every scope `ci.runner` is one
label (letters, digits, `.`, `_`, `-`), never `self-hosted` and never
`ubuntu-slim`: GitHub ends a job on that single-CPU runner after 15 minutes,
and a plan or an apply can take longer.

Runners need `bash`, `git`, `gh`, `jq` and `openssl`; Go and OpenTofu are
installed by the jobs (`setup-go`, `setup-opentofu` at the engine's
`.opentofu-version`).

## Inputs and secrets

Full reference: [docs/reference/ci-workflows.md](reference/ci-workflows.md) and [token permissions](reference/permissions.md).

The tables below are the three state workflows'. The updater, `ghyaml-updatecli.yml`, takes `runner` only and two secrets of its own, `GHYAML_UPDATE_APP_CLIENT_ID` and `GHYAML_UPDATE_APP_KEY`; see [Engine updates](#engine-updates).

| Workflow | Input | Type | Meaning |
|---|---|---|---|
| all | `runner` | string, required | `ci.runner` |
| all | `scope` | string, required | `repos.visibility`; see below |
| plan-apply | `approve_digest` | string, default empty | the digest of a held unsafe plan (64 lowercase hex, no `sha256:` prefix) |
| all | `kind` | string, default `user` | `user` or `org`; must equal `kind` in `github-yaml.yaml` (`inputs.kind`, checked by `validate --ci-kind` in plan-apply's plan job, adopt's export-plan and, for kind `org`, rotate's rekey) |
| plan-apply | `unsafe` | string, default `hold` | `hold` or `auto`; must equal `ci.unsafe` in `github-yaml.yaml` (default `hold`; checked by `validate --ci-unsafe`). The caller passes it only for `ci.unsafe: auto`. See [Gating](#gating) |
| rotate | `purge_history` | boolean, default false | squash the state branch's history after the rekey |
| adopt | `repos` | string, required | repository names separated by spaces, or `missing`; at most 20 |

| Secret | plan-apply | rotate | adopt | Where it lives |
|---|---|---|---|---|
| `GHYAML_READ_TOKEN` | kind `user` | kind `user` | kind `user` | repository secret |
| `GHYAML_STATE_KEY` | required | required | required | repository secret |
| `GHYAML_WRITE_TOKEN` | kind `user` | kind `user` | — | environment secret of `apply` (and `apply-review`) |
| `GHYAML_STATE_KEY_NEXT` | — | required | — | repository secret, during a rotation only |
| `GHYAML_STATE_REPO` | kind `user`, scope `public` | kind `user`, scope `public` | kind `user`, scope `public` | repository secret |
| `GHYAML_READ_APP_CLIENT_ID`, `GHYAML_READ_APP_KEY` | kind `org` | kind `org` | kind `org` | repository secrets ([Organizations](#organizations)) |
| `GHYAML_BILLING_EMAIL` | kind `org` | — | kind `org` | repository secret |
| `GHYAML_WRITE_APP_CLIENT_ID`, `GHYAML_WRITE_APP_KEY` | kind `org` | kind `org` | — | environment secrets of `apply` |
| `GHYAML_DEPENDABOT_READ_APP_CLIENT_ID`, `GHYAML_DEPENDABOT_READ_APP_KEY` | with `ci.dependabot_apps` | — | — | repository secrets ([Dependabot Apps](dependabot.md#github-apps-for-the-dependabot-step)) |
| `GHYAML_DEPENDABOT_WRITE_APP_CLIENT_ID`, `GHYAML_DEPENDABOT_WRITE_APP_KEY` | with `ci.dependabot_apps` | — | — | environment secrets of `apply` (and `apply-review`) |
| `GHYAML_READ_APP_ID`, `GHYAML_WRITE_APP_ID` | declared, never read (v0.4.0 names) | — | — | delete them after the upgrade to v0.4.1 |

At the `workflow_call` boundary plan-apply and adopt require only
`GHYAML_STATE_KEY`, and rotate `GHYAML_STATE_KEY` and
`GHYAML_STATE_KEY_NEXT`; each job checks the names of the caller's kind in
its "Secrets present" step and fails on an empty one. Until v0.4.2 rotate
and adopt also required `GHYAML_READ_TOKEN` (and rotate
`GHYAML_WRITE_TOKEN`) there; kind `user` still needs them, through Secrets
present. Adopt declares no write secret of either kind.

What each workflow does with `scope`:

- **plan-apply**: the `plan` job runs `validate --ci-scope <scope>`, which
  fails when `scope` differs from `repos.visibility` in `github-yaml.yaml`;
  no apply job runs without that job. In scope `public`,
  `GHYAML_STATE_REPO` must be set and the plan job does not list the held
  changes. In scope `public`, or when the repository is public, a failed
  state push uploads nothing (a public repository's artifacts are public); elsewhere the apply job
  uploads the encrypted state files as the artifact `encrypted-state`
  (7 days). Likewise the plan job uploads the sealed plans (`plans-<run
  attempt>`, 1 day) only where neither is public ([One plan per
  run](#one-plan-per-run)).
- **adopt**: `preflight` refuses kind `org` with scope `public`
  (`organization CI adoption is private or all scope only`), and, outside
  scope `public`, a config repository that is public (its logs and
  artifact would publish repositories that need not be public). Scope
  `public` (kind `user`) runs from a config repository of any visibility.
  `export-plan` runs `validate --ci-scope <scope> --ci-kind <kind>`. In
  scope `public`, `GHYAML_STATE_REPO` must be set, and the unsupported
  baseline goes to the state repository only ([Adopt](#adopt)).
- **rotate**: `scope` is not compared with `github-yaml.yaml`. It only
  decides whether `GHYAML_STATE_REPO` must be set (kind `user`, scope
  `public`); kind `org` never reads it. `rekey` itself reads
  `repos.visibility` from `github-yaml.yaml`.

Secrets are passed by name (never `secrets: inherit`); an environment secret
resolves inside the called job that sets `environment:`. A secret the caller
does not pass arrives empty without an error, so every job checks that each
secret it needs is set before using it.

## Gating

The plan job runs `plan-all --secrets env --log summary --classify` and
outputs `changes`, `class` (`safe` or `unsafe`) and `plan_digest`.

| Event | Ref | Plan | Result |
|---|---|---|---|
| pull request (same repository) | PR | changes | plan only |
| pull request from a fork | — | — | refused in preflight |
| push, dispatch without `approve_digest` | `main` | safe | `apply` runs in environment `apply` |
| push, dispatch without `approve_digest` | `main` | unsafe, private repository, `ci.unsafe: hold` (the default) | `apply-skipped` prints the held changes, the digest and the dispatch command; nothing applies |
| push, dispatch without `approve_digest` | `main` | unsafe, private repository, `ci.unsafe: auto`, started and re-run by the owner (kind user) or any run that passed the organization owner check (kind org) | `apply` runs in environment `apply`, as for a safe plan; `apply-skipped` does not run |
| push without `approve_digest` | `main` | unsafe, private repository, `ci.unsafe: auto`, kind user, `github.actor` or `github.triggering_actor` not the owner | as under `hold`: `apply-skipped` prints the held changes, the digest and the dispatch command; nothing applies |
| push, dispatch | `main` | unsafe, public repository | `apply` runs in environment `apply-review` (required reviewer: the owner), whatever `ci.unsafe` says |
| dispatch with `approve_digest` | `main` | any | `apply` runs only if `approve_digest` equals the plan job's digest; otherwise it fails before applying |
| any | not `main` | — | no apply job |
| schedule | `main` | — | drift: `--require no-changes`, never applies |

Every apply applies only a plan whose digest equals the plan job's (and the
approved one, when given): a plan the owner did not see is never applied.
Where the scope and the repository are both not public, a run's first
apply applies the plan job's own saved plans
([One plan per run](#one-plan-per-run)); in scope `public` or a public
repository, and on a re-run of apply alone, it plans again first and
compares that plan's digest. The owner applies a held unsafe plan with:

```sh
gh workflow run github-as-code.yml --ref main -f approve_digest=<hex>
```

Where the scope and the repository are both not public, the plan job's
summary lists the held changes (`.plans/changes.txt`) and `apply-skipped`
prints them, up to 96 KiB; above that `apply-skipped` prints `changes.txt is
larger than 96 KiB, the most apply-skipped can print; see the plan job
summary` instead. Elsewhere neither job shows them.

**Prevent self-review** on `apply-review`: leave it off. The owner is the one
who triggers and approves; with it on, a public repository's unsafe apply
can never be approved.

**A reviewer on `apply-review`.** In a public repository the preflight of
plan-apply and rotate (step "apply-review has a required reviewer"; kind
`user`, not a Dependabot run) reads the environment with the read PAT
(`GET /repos/{repo}/environments/apply-review`, which GitHub lists under the
Actions repository permission, read) and fails unless one of its
`protection_rules` of type `required_reviewers` names a reviewer: an unsafe
plan and the rekey run there, and that reviewer is their only review. A
404 fails with `this repository is public and has no environment
apply-review`, no reviewer with `the environment apply-review has no
required reviewer`, and any other failed call with `cannot read the
environment apply-review with GHYAML_READ_TOKEN` and gh's error. A
repository that is not public makes no such call.

### One plan per run

Where the scope and the repository's live visibility are both not public, a
push or dispatch on `main` plans once. After Plan, the plan job seals all of
`.plans` with the state key (`plans pack`, step Pack plans) and uploads it
as the artifact `plans-<run attempt>` (Upload plans); its ID is the plan
job's output `plans_artifact`, beside `plan_attempt`, the run attempt that
made it. The apply job, after Approve and in that same attempt only,
downloads that artifact of the same run by its ID (Download plans), unpacks
it (`plans unpack`, Unpack plans) and `apply-all` applies the saved plans.

- **Sealed, and never public.** `.plans` holds plaintext beside the plans
  (the addresses of `changes.txt`, API diffs with live values, resolved
  import IDs), so the whole directory is sealed with the state key and the
  artifact is unreadable without it. Each saved plan also holds the prior
  state, encrypted. A public repository's artifacts are public, and state
  is never put there, even encrypted (the same rule as `encrypted-state`):
  in scope `public` or a public repository nothing is uploaded and the
  apply job plans again, as before. That covers
  `apply-review` too, whose approval may wait up to 30 days.
- **Refused unpack.** Unpack writes nothing and fails when the bundle does
  not open with the state key, when it was packed for another config
  directory path (OpenTofu applies a saved plan against the paths it
  recorded), when `.plans` already holds files, or when the digest it
  recomputes from the unpacked summary, `changes.txt` and state blobs is not
  the plan job's `plan_digest`. Nothing is applied, and Push state finds no
  state clone and pushes nothing.
- **1 day.** The artifact is kept 1 day; only the attempt that made it
  downloads it. GitHub removes expired artifacts on its own schedule, so
  the expiry is approximate. Safety rests on the digest, the attempt check
  and `state moved since plan`, never on the expiry.
- **Re-runs.** Only a run's first apply uses the saved plans. "Re-run this
  job" or "Re-run failed jobs" on apply keeps the plan job's outputs of the
  earlier attempt, so it plans again, as before, and applies only when that
  plan's digest equals the plan job's; it refuses (`the plan changed since
  the plan job; nothing was applied`) when the new plan differs. After a
  partial apply, or a `state not pushed` (exit 75) whose plan updated or
  deleted something, it does; a plan that only created or imported can
  plan the same again, and applying it then fails on what already exists,
  so after exit 75 follow "After exit 75" in the config repository's README
  rather than re-running. Saved plans would apply again there: after exit 75 GitHub is
  written but the state branch is not, so the state they were made against
  still looks current. Start a new run ("Re-run all jobs", or a dispatch)
  to plan and apply afresh.
- **No second look at GitHub.** A change made on GitHub between the plan
  job and the apply job is not re-checked before apply, as the second plan
  used to do. The gap is the time between the two jobs: normally seconds to
  minutes, longer while the apply job waits in the `state` concurrency
  group behind another apply (or a rekey). A held unsafe plan is not
  affected: a new dispatch run applies it, and that run plans afresh.

### Unsafe plans applied on merge (`ci.unsafe: auto`)

By default (`ci.unsafe: hold`) an unsafe plan on `main` in a repository that
is not public waits for the dispatch above. With `ci.unsafe: auto` in
`github-yaml.yaml`, every plan on `main` applies, unsafe ones included.

What applies is the plan current at the push or dispatch, not the one the
pull request showed: the push plans against GitHub as it is then, so it
applies anything merged to `main` since, including drift the pull request
did not show. The collaborators and labels resources are authoritative: a
collaborator added on GitHub is removed and a label created there is
deleted (provider 6.13.0: `updateUserCollaboratorsAndInvites` and
`resourceGithubIssueLabelsCreateOrUpdate` remove what the config does not
list), for every repository whose file manages `access` or `labels`. Under `hold` such a change is unsafe and
waits; under `auto` it applies on the next push. The daily drift run
reports it, if it runs first.

**Prerequisite:** a ruleset on `main` that requires a pull request, with no
bypass. Without one, a push straight to `main` applies its unsafe changes
with no pull request at all.

**Who can trigger it.** Kind user: an unsafe plan applies without a digest
only when both `github.actor` (who pushed or merged) and
`github.triggering_actor` (who re-ran it, on a re-run) are the repository
owner (`github.repository_owner`, compared ignoring case). A push by anyone
else, such as an installed App's bot merging its own pull request
(automerge), a deploy key or another user, falls back to `hold`:
`apply-skipped` prints the digest and the owner dispatches it. The
collaborator check cannot see Apps or deploy keys, so this actor check is
what stops them. Kind org: the preflight already requires both actors of a
push or dispatch to be active organization owners, so a push by an App or a
bot fails there.

Then:

- `apply-skipped` never runs for an unsafe plan, and no digest or dispatch
  command is printed: a merged destructive change applies immediately (a
  removed collaborator, a deleted label or ruleset, an archived repository,
  a loosened ruleset), in environment `apply`, with the write credentials
  of that environment. A plan that deletes or replaces a repository still
  fails its stack and never applies
  ([Repositories are archived, never deleted](explanation/how-it-works.md#repositories-are-archived-never-deleted)).
- Everything else stays: the apply job applies only plans whose digest
  equals the plan job's (and `approve_digest`, when a dispatch gives one);
  pull requests and the drift run never apply; a dispatch must come from
  `main`; the owner dispatch and organization owner
  checks, and the write secrets only in environment `apply`, are unchanged.
  The owner dispatch check covers dispatches only; a push is gated by the
  actor check above.
- In a repository that is public (live visibility), an unsafe plan still
  applies in `apply-review`, after its reviewer.
- `ci.unsafe: auto` is refused in scope `public`: by `validate` (and every
  command that loads `github-yaml.yaml`), and by the preflight, which fails
  a run whose `unsafe` input is `auto` with scope `public`. A public config
  repository keeps its required reviewer.

How the workflow learns it: `upgrade` renders `unsafe: auto` into the
caller's `with:` (only for `auto`, so the caller of a config without the
key is unchanged), and the plan job runs `validate --ci-unsafe <input>`,
which fails when the input differs from `ci.unsafe`; no apply job runs
without that job. Turning it on therefore takes a change to
`github-yaml.yaml` and to a workflow file, both on `main`; with the ruleset
above, both go through a pull request. Set `ci.unsafe`, run `go tool
github-yaml upgrade`, and merge both files in one pull request.

## The digest

`plan-all` writes `.plans/changes.txt`, one line per planned change: stack,
resource address, action, and a SHA-256 of the new values with sensitive
values redacted at every depth and provider-computed attributes left out (so
two runs of the same plan agree). It ends `.plans/summary.txt` with `#
retries: <n>, waited: <d>` and, as its last line, `# digest: sha256:<hex>`: a
hash of the summary's stack lines, of `changes.txt`, and of the state blob
each stack planned against. `plan-all` prints the same value on stdout as
`digest: sha256:<hex>`, after its `phases: …`, `API budget used: …` and
`retries: <n>, waited: <d>` lines ([run flags](reference/limits.md#flags)). A later single `plan` drops the `# digest`
line from `summary.txt`. Two plans with equal counts but different
changes, or planned against different state, have different digests.

Cross-check a held plan locally before approving it: `task plan-all --
--classify` prints `digest: sha256:<hex>` with the same value when the tree
and the state match what CI planned. Pass the 64 hex digits, without
`sha256:`, as `approve_digest`.

## Adopt

`adopt.yml`, dispatched from `main` (or `gh workflow run adopt.yml -f
repos="web api"`). Any other event or ref fails `adopt runs only from a
workflow_dispatch on main` in preflight. Kind `org` is described under
[Organizations](#organizations); this section holds for both kinds.

1. **preflight**: the scope rules above, then, for kind `user`, the owner
   started it, the secrets are set, and no collaborator besides the owner
   (listed with the workflow's own `GITHUB_TOKEN`, not a PAT); for kind
   `org`, the organization owner checks with a read App token.
2. **export-plan** (`contents: read`; the read PAT, or for kind `org` read
   App tokens): `adopt-check` validates the names (valid, not already in
   `repos/` in any case spelling, owned by this owner, in this config
   repository's scope; `missing` resolves to every unmanaged repository,
   empty ones skipped), `export --repo <name> --no-push` each, then
   `plan-all --only <names> --require adopt-clean --classify --log summary`
   (`plan-all` refuses an empty `--only`, exit 2, rather than plan every
   stack). The files and the summary go to an artifact, only after those
   plans pass.
3. **open-pr** (`contents: write`, `pull-requests: write`, no PAT, no App
   token): commits the files on branch `adopt/<run id>-<run attempt>` (a
   re-run pushes its own branch; nothing deletes the earlier one) and opens
   a pull request as `github-actions[bot]` whose body lists every name and
   the plan summary. The title is `adopt: <names>`, cut to at most 120
   characters as `adopt: <first names> and <n> more`. When `gh pr create`
   fails, the job still succeeds: the branch stays pushed, and a warning
   and the job summary carry gh's error and a compare link to open the
   pull request by hand. `gh pr create` fails this way while "Allow GitHub
   Actions to create and approve pull requests" (Settings, Actions,
   General) is off.

A pull request opened with the workflow's `GITHUB_TOKEN` gets its CI in an
approval-required state: select **Approve workflows to run** on it. Approve
it only when its diff touches nothing but `repos/*.yaml` (and, outside
scope `public`, `unsupported.txt`): its plan runs the branch's code. Kind
`user`: if the approved run reports missing secrets, close and reopen the
pull request (owner action) so the run starts from the owner. Kind `org`:
see "The adopt pull request" under [Organizations](#organizations). Merging applies the adoption like any
change (imports are `class=safe`; a config or state repository is
`unsafe(self)`).

The read credential runs `export` here. What it cannot read (Actions secret
names, webhooks) is recorded as `unreadable`, never as a change; `export
--check-unsupported` treats such a line as unknown, leaves it out of the
comparison and names it on stderr (`export: <stack>: <item>: not readable,
not compared`; with `--log summary`, only their count). `missing` lists the
repositories the read credential can see: give the read PAT "All
repositories", or install the read App on all repositories, to adopt by
`missing`.

**Scope `public`** (kind `user`). The adopted repositories are public, so
the run's logs, step summary and artifact may be public too, and it runs
from a config repository of any visibility. The logs and step summary
carry names and counts, not attribute values. The artifact and the adopt
pull request carry the adopted repositories' `repos/*.yaml`, which merging
publishes anyway, and the plan summary:

- `export` and `plan-all` print summaries only: `--log summary` is forced
  in a public-scope run when `CI=true`. `export` then prints `unsupported:
  <stack>: <n> item(s)` instead of the items, counts for
  `--check-unsupported`, and each error as one line without GitHub's
  message;
- `adopt-check` refuses every name it cannot adopt with the same `<name>:
  not a public repository of this owner` (no visibility, owner or other
  name), and a failed call with `<name>: cannot check it on GitHub (HTTP
  <status>)`. A name typed into the dispatch of a public repository belongs
  to its run, which anyone can read;
- the unsupported baseline (`unsupported.txt`) stays in the state
  repository that `GHYAML_STATE_REPO` names, never in the config
  repository, the artifact or the adopt branch: Plan stages it only outside
  scope `public`, open-pr's "Allowed files only" fails on an artifact that
  holds one, and the branch push copies it only outside scope `public`.
  `export --no-push` commits it in the state clone without pushing. Once
  the plan is adopt-clean, the step Push the baseline runs `state push
  --baseline-only`, which refuses (and pushes nothing) when the state clone
  holds any other change, and pushes the baseline. A run that is not
  adopt-clean pushes nothing to the state repository, and a failed push
  fails the job before the upload, so no pull request opens.

That push uses the read PAT, from a job without an environment and outside
the `state` concurrency group (joining it could cancel a queued apply; the
push rebases and retries instead, and a real conflict fails with `state
moved`: re-run the job). So, in scope `public`, the read PAT's selection
must include the state repository with Contents read and write.

A pull request closed unmerged leaves its baseline lines in the state
repository, for stacks without `repos/<name>.yaml`. `export
--check-unsupported` reports them with their own verdict, `orphaned: <line>`
(with `--log summary`, `orphaned: <n>`) and on stderr `export: <n> baseline
line(s) for stacks not in this config repo (an adoption not merged?); run
export --check-unsupported --update`, exit 1; `--update` drops them.

## Tokens

Both tokens are fine-grained PATs of the owner. The read PAT needs read
permissions plus Contents read and write (GitHub shows merge settings only to
contents:write), and Actions read for `ci.watch`. The write PAT is an
environment secret of the apply environments only.

Repository permissions, from GitHub's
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
harmless); preflight fails such a plan first (see [Preflight](reference/planning.md#preflight)). The cost: the read PAT can push to every
repository in its selection. Only the owner's own pull requests and pushes
get the secret (fork pull requests are refused, Dependabot gets no secrets,
and the preflight refuses other collaborators), so the added risk is a
stolen token or a bad change in the owner's own pull request.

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
part-way" under [Plan classification](reference/planning.md#plan-classification-adopt-clean)).
A PAT with access to all repositories needs no such step.

A missing permission fails the call with 403, possibly after an apply has
begun writing, and GitHub names the permission it wanted in the response
header `X-Accepted-GitHub-Permissions`. A missing Contents write on the plan
token is the exception: GitHub answers 200 without the merge settings.

In scope `public` the read PAT also pushes the state repository: adopt's
`export --no-push` commits the unsupported baseline in the state clone, and
Push the baseline (`state push --baseline-only`) pushes it once the plan is
adopt-clean ([Adopt](#adopt)). So the read PAT's selection must include the
state repository with Contents read and write. Every other state push uses
the write PAT, in an apply environment.

The preflight's collaborator check uses the workflow's own `GITHUB_TOKEN`
(GitHub lists "List repository collaborators" under the Metadata repository
permission, read, for installation access tokens), so no PAT needs the
config repository for it. The read PAT still needs the config repository
where the plan reads it: in scope `private` or `all` the state branch is on
it, and its stack when `repos/` manages it.

## Organizations

An organization config repository in state mode git gets three callers,
`github-as-code.yml`, `adopt.yml` and `rotate-state-key.yml`, which pass
`kind: org` (`inputs.kind`) to `ghyaml-plan-apply.yml`, `ghyaml-adopt.yml`
and `ghyaml-rotate.yml` (before v0.5.0, `github-as-code.yml` alone).
`ci.runner` is required for kind `org`: it is what turns the callers on,
and `init --kind org --state git` without `--runner`, or an org config
without `ci.runner`, has no callers. Org CI is for
`repos.visibility` `private` or `all` only (`ci:` with scope `public` is
refused): the state stays on the config repository's own `tfstate` branch,
encrypted with the state key, exactly as for a user in those scopes, so
the organization passes no `GHYAML_STATE_REPO`. The updater caller is a fourth, only with
`ci.engine_updates: updatecli` ([Engine updates](#engine-updates)). An organization in state
mode s3 has no CI. Rotating the state key and adopting repositories still
work locally too (`task rekey`, `task adopt-repo`).

Two GitHub Apps split read from write. The CLI does not mint App tokens;
each job mints an installation token with `actions/create-github-app-token`
(pinned by commit, `client-id`, `private-key` and `owner: ${{
github.repository_owner }}`, so the token covers every repository the App
is installed on) right before the step that uses it. The token is that
step's `GITHUB_TOKEN`: the CLI's GitHub reads use it, and git clones and
pushes the state branch with it (an `AUTHORIZATION: basic` header of
`x-access-token:<token>`, the form GitHub documents for HTTP Git access
with an installation token). OpenTofu never gets it; it authenticates as
the App from `GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID` and
`GITHUB_APP_PEM_FILE`.

| Secret | Holds | Where it lives | Used by |
|---|---|---|---|
| `GHYAML_READ_APP_CLIENT_ID`, `GHYAML_READ_APP_KEY` | the read App | repository secret | plan-apply: the owner checks of preflight and apply, Plan, Watch workflows, Plan again (a re-run of apply alone); clones the state branch. adopt: the owner checks, Export, Plan, Plan the organization. rotate: the owner checks of preflight and rekey |
| `GHYAML_STATE_KEY` | the state key, `<key-id>:<passphrase>` | repository secret | plan-apply: Plan, Pack plans, Unpack plans (or, on a re-run of apply alone, Plan again), Apply, Push state. adopt: Plan, Plan the organization. rotate: Rekey |
| `GHYAML_STATE_KEY_NEXT` | the next state key, during a rotation only | repository secret | rotate: Rekey |
| `GHYAML_BILLING_EMAIL` | the organization's billing email | repository secret | plan-apply: Plan, Plan again (a re-run of apply alone), Apply. adopt: Plan, Plan the organization (`TF_VAR_billing_email`). Never rotate |
| `GHYAML_WRITE_APP_CLIENT_ID`, `GHYAML_WRITE_APP_KEY` | the write App | environment `apply` | plan-apply: Apply, Push state. rotate: Rekey, FORCE PUSH tfstate; both push the state branch. Never adopt |

**The App's client ID.** A `*_APP_CLIENT_ID` secret holds the App's client
ID (`Iv23…`), shown as Client ID on the App's settings page (organization
settings, Developer settings, GitHub Apps, the App's Edit), not its numeric
App ID; a `*_APP_KEY` secret holds a private key generated on that page.
The token steps pass it as `client-id`: `create-github-app-token` v3
deprecates `app-id` ("Use 'client-id' instead."). OpenTofu gets the same
value as `GITHUB_APP_ID`: the provider uses that string as the `iss` of the
JWT it signs, and GitHub accepts the client ID or the App ID there and
recommends the client ID
([Generating a JSON Web Token (JWT) for a GitHub App](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-json-web-token-jwt-for-a-github-app)).
A local `op.env` may keep the numeric App ID in `GITHUB_APP_ID`; both
work. The v0.4.0 secrets `GHYAML_READ_APP_ID` and `GHYAML_WRITE_APP_ID`
stay declared, so a caller that still passes them is a valid call, but no
step reads them: a caller that passes only them fails Secrets present with
`GHYAML_READ_APP_CLIENT_ID is empty: set GHYAML_READ_APP_CLIENT_ID (the
App's client ID, Iv23…, …)`. A later release removes them from the
declaration; delete the two secrets once the caller is upgraded.

The environment `apply` must be deployable from `main` only, and the two
write secrets must live only there: a repository or organization secret
reaches every job, pull request runs included, so the plan job's Secrets
present step fails (`a write secret of kind org (GHYAML_WRITE_APP_*) is a
repository or organization secret; move it to the environment apply`) when
any of them (`GHYAML_WRITE_APP_CLIENT_ID`, `GHYAML_WRITE_APP_KEY`, or the
v0.4.0 `GHYAML_WRITE_APP_ID`) is set outside the environment; rotate's
preflight, which has no environment, fails the same way on the two
`*_CLIENT_ID`/`*_KEY` names. It sees only whether one is set, never its
value. An organization config repository is never public, so the apply
job unpacks the plan job's plans, checked against the plan job's digest
([One plan per run](#one-plan-per-run)); a re-run of apply alone plans
again with the read App instead. Then it mints the write App token and
applies; `apply-all` pushes the state as it goes. Push state, the final
step, mints a write App token of its own (Apply's may be past its hour) and
pushes what is left; see "After exit 75" in the config repository's README
when it fails. The write App never reaches a pull request run. The read App
has Contents write (below), so it can push, also to `main` and to the
`tfstate` branch; a push by anyone other than an active organization owner
never applies (the preflight below). As defense in depth, protect `main`
with a ruleset that requires a pull request, with no bypass.

**Read App permissions.** Repository: Metadata read, Administration read,
Actions read, Contents: read and write (GitHub shows merge settings only to
contents:write, so a plan without it reads every merge setting as unset;
git clones the state branch with it), Issues read, Variables read, Pages
read. Organization: Administration read, Members read, Self-hosted runners
read. Once the config repo opts in to custom properties
(`org/custom-properties.yaml` exists), also organization Custom properties
read: it reads the property definitions (a repository's values need only
Metadata read).
Once the config repo opts in to org rulesets (`org/rulesets.yaml` exists),
organization Administration read and write instead of read: GitHub's
permission data lists Administration write even for reading org rulesets
(`GET /orgs/{org}/rulesets`, `GET /orgs/{org}/rulesets/{id}`), so the read
App can then also change the organization's settings; not verified live.
An `org/org.yaml` `oidc` key (the Actions OIDC claims) needs no more than
the organization Administration read the read App already has: GitHub's
permission data lists Administration read for reading the OIDC custom
property inclusion list and the subject claim template; not verified live.
Install it on all repositories. With Contents write, the read App can
still push to the organization's repositories; it cannot administer them
or the organization.

**Ruleset bypass actors.** GitHub returns a ruleset's `bypass_actors` only to
a token with write access to the ruleset, so the read App reads them back as
empty. A plan whose only change to a ruleset (repository or organization) is
adding the `bypass:` list of its YAML would then show an update on every run,
which applying never clears. The engine asks GitHub for the ruleset
(`GET /repos/{owner}/{repo}/rulesets/{id}`, `GET /orgs/{org}/rulesets/{id}`);
when the answer has no `bypass_actors` at all, it plans again with that ruleset
excluded (`-exclude`, OpenTofu 1.9 or later) and prints `warning:
rulesets[<name>]: bypass actors not compared: ...`. Such a ruleset's bypass
actors are not verified by plan, and a change to them in the YAML alone is not
in the plan. A ruleset that changes more than its bypass actors stays in the
plan (excluding it would drop the other change), with the same warning.
Applying it writes the YAML's bypass actors, and the plan cannot show whether
that adds one, so `--classify` never calls such an update of a ruleset that
is active before and after safe: when its other changes loosen it, it is
`ruleset-weakened`; when they tighten it or are neutral (undoing a rename
made on GitHub), it is `ruleset-bypass-unreadable`, held for review like any
unsafe plan ([Gating](#gating)). A ruleset that is not active before and after is
classified as if its bypass actors were readable (a bypass change alone does
not make it unsafe). A token that can read the bypass actors plans and
classifies as usual.

**Write App permissions.** Repository: Actions read, Administration read
and write, Contents: read and write (it pushes the state branch of the
config repository), Issues read and write, Pages read and write, Variables
read and write, Metadata read. Organization: Administration read and
write, Members read and write, Self-hosted runners read and write. Once
the config repo opts in to custom properties (`org/custom-properties.yaml`
exists), also organization Custom properties admin (creating, updating and
deleting a property definition needs admin; read and write is not enough)
and repository Custom properties read and write, for setting a
repository's values and clearing the ones the YAML does not set (the API
step after the OpenTofu apply). Org rulesets need no more than the
organization Administration read and write it already has, and neither do
the Actions OIDC claims of an `org/org.yaml` `oidc` key: Administration
write covers adding and removing a property in the OIDC inclusion list
(the API step after the OpenTofu apply) and setting the subject claim
template. The names and
levels are GitHub's permission data for fine-grained tokens and Apps, github/docs@65078419f0c9041fbb2540a2d561b490af7d558c, `src/github-apps/data/fpt-2022-11-28/` (`fine-grained-pat-permissions.json`,
`server-to-server-permissions.json`); not verified live. It must
be installed on the config repository.

**Preflight.** Besides the checks every run makes (a pull request from this
repository, the engine version, the secrets of the kind), the preflight
checks, with a read App token:

- the repository is private or internal, read from `GET /repos/{repo}`
  (`.visibility`; a schedule event carries no repository object). Any other
  value, an empty one or a failed call fails with `an organization config
  repository must be private or internal`;
- every user with write access to it is an active organization owner: each
  entry of `repos/{repo}/collaborators?affiliation=all` (direct grants,
  team grants, the base permission and outside collaborators) whose
  `permissions.push` is not `false` (a missing value counts as write) must
  be in `orgs/{org}/members?role=admin`, and an empty list (the owners
  always appear) fails. Organization owners already hold every power over
  the repository (its secrets, its workflows), so they are the only write
  principals CI accepts. The step prints counts, never a login.
  Installed GitHub Apps and deploy keys are not users, so this check does
  not see them: an App installed with Contents write, or a deploy key with
  write access, can still push a branch;
- every run but the drift schedule and a Dependabot pull request (a push,
  a dispatch or a pull request) was started, and re-run, by an organization
  owner: `orgs/{org}/memberships/{actor}` must be `active` with role
  `admin` for both `github.actor` and `github.triggering_actor`. A push by
  an App's installation token (its actor is the App's bot) fails here, and
  so does a pull request an App opened or pushed to: a pull request's plan
  runs code its branch chose (`go.mod` can replace the engine) while it
  holds the read App key. Open and update pull requests as an organization
  owner. One exception, the adopt pull request below: for a
  `pull_request` run whose `github.actor` is exactly
  `github-actions[bot]`, whose head repository is this repository and
  whose head branch starts with `adopt/` (and has more after it), only
  `github.triggering_actor` is checked, and it must be an active
  organization owner. Dependabot's pull requests skip the check: they get
  no secrets and only validate. The drift schedule runs `main`'s code. "Re-run
  this job" on apply reruns apply alone and keeps the preflight's result,
  so the apply job runs the same check again after Unpack plans (or Plan
  again), before it mints either write App token; Push state runs only
  after that check passed.

**The adopt pull request.** `adopt.yml` opens its pull request as
`github-actions[bot]`, from branch `adopt/<run id>-<run attempt>` of this
repository. GitHub runs the workflows of a pull request opened by
`github-actions[bot]` once a user with write access approves them
("Approve workflows to run"; GitHub changelog 2026-06-11,
[Bot-created pull requests can run workflows if approved](https://github.blog/changelog/2026-06-11-bot-created-pull-requests-can-run-workflows-if-approved/));
here that user is an
organization owner, since no one else has write access. The exemption above
lets that approved run pass "Started by an organization owner" when the
approver is an organization owner. Every other run keeps the rule that both
actors are organization owners; in adopt and rotate, and in plan-apply's
apply job, the event is never `pull_request`, so the exemption cannot fire
there. If the approved run reports the approving owner as both actors,
the both-owners rule passes it instead; if it fits neither rule, it fails
"Started by an organization owner": adopt those repositories locally with
`task adopt-repo`.

Residual risk, accepted by approving: anything that can make
`github-actions[bot]` push to an `adopt/` branch of this repository (a
workflow with `contents: write`) gets a run with the read App key once an
organization owner approves it, and that run uses the branch's `go.mod`.
The approval is the review: approve only a pull request whose diff touches
nothing but `repos/*.yaml` and `unsupported.txt`. The engine does not check
the diff.

**Adopt** (`ghyaml-adopt.yml`, kind `org`, scope `private` or `all`). It
runs only from a `workflow_dispatch` on `main`. preflight checks the kind,
the secrets, and, with a read App token, the organization owner checks
above (the visibility, the write principals, both actors). export-plan runs
`validate --ci-kind org`, checks the owners again with its own read App
token (so "Re-run this job" on export-plan alone, which keeps preflight's
result, checks too), then mints a fresh read App token right before each of
Export, Plan and Plan the organization. Plan the organization runs `plan
--org --require no-changes`: an adoption that changes the organization
stack (a repository's runner group or `archived` there) fails it, and
nothing is uploaded; adopt such a repository locally with `task
adopt-repo`. It runs after Plan has staged `summary.txt`, so the pull
request shows plan-all's summary. `adopt-check` lists `missing` through the
organization's repositories, which with an App token are only those the
read App is installed on. open-pr then opens the pull request above.

Threat model: adopt holds no write App secret, but the read App has
Contents write on every repository it is installed on, and its tokens are
minted for the whole organization, so each read App token in adopt, and the
key that Plan and Plan the organization get as `GITHUB_APP_PEM_FILE`, could
push to any repository of the organization. What guards them: the run is a
`workflow_dispatch` on `main`, so the code that holds them is `main`'s
`go.mod`; both actors are active organization owners, checked in preflight
and again in export-plan before the first token reaches engine code; and
every user with write access is an organization owner. plan-apply's plan
job already gives the same key to a pull request's branch code.

**Rotate** (`ghyaml-rotate.yml`, kind `org`). For both kinds it runs only
from a `workflow_dispatch` on `main`: preflight fails `rotate runs only
from a workflow_dispatch on main (got <event> on <ref>)` before any secret
is used, since rekey runs the dispatched ref's `go.mod` with the write
credential and both state keys. For kind `org` preflight runs the owner
checks above with a read App token and refuses a write App secret outside
the environment. rekey runs in environment `apply` and the `state`
concurrency group: `validate --ci-kind org`, the owner check again with a
read App token (a re-run of rekey alone keeps preflight's result), then a
write App token right before Rekey. With `purge_history`, a second write
App token and FORCE PUSH tfstate run only when that owner check passed.
Rekey gets no `GITHUB_APP_*` and rotate takes no `GHYAML_BILLING_EMAIL`:
`rekey` never starts the GitHub provider, so for kind `org` it needs only
`GITHUB_TOKEN` and `GITHUB_YAML_STATE_KEY` (and the next key). The write
App's tokens are minted only in rekey.

**Token lifetime.** An installation token lasts 1 hour. A plan or an apply
step that runs longer than that fails with GitHub's 401 from that point on
(the CLI's reads and git; OpenTofu mints its own App tokens from the key);
the plan job's timeout is longer than an hour, so time the first plan of a
large organization.

**Locking.** The apply jobs run one at a time (the `state` concurrency
group). A local run pushes to the same `tfstate` branch: the push rebases
onto the remote and refuses a state file that changed since its plan
(`state moved`), as for a user config repository.

**Runner.** A runner scale set registered to the config repository alone
(repository level, so no organization runner group is needed); it needs
`bash`, `git`, `gh`, `jq` and `openssl`, and network reach to GitHub.

## Engine updates

By default Dependabot bumps the engine in `go.mod`, and that pull request
fails CI until `upgrade` runs on its branch
([update flow](upgrading.md#update-flow)). With `ci.engine_updates:
updatecli` the engine opens the whole upgrade itself: `upgrade` renders the
caller `.github/workflows/updatecli-engine.yml` and makes Dependabot ignore
exactly the engine module (every other Go dependency is still Dependabot's).
`validate` fails while the three disagree: an opt-in without the intact
caller or the ignore, or a caller or an ignore left behind after an opt-out.
The files are read as YAML, so any valid spelling of the key counts.

`ghyaml-updatecli.yml` runs weekly, or from a `workflow_dispatch`, on `main`
only, on `ci.runner` like every other job. It has three jobs:

| Job | Holds | Does |
| --- | --- | --- |
| `discover` | no secret, a read-only token | Finds the newest stable release (Updatecli reads the engine repository's tags; a prerelease never matches), then resolves it once with `update-resolve`: version, commit and the module's two `go.sum` hashes, checked against the checksum database. Nothing to do when `go.mod` is already there or newer. |
| `generate` | no secret, a read-only token | Checks out the commit `discover` saw and runs the upgrade: `go get -tool`, `go mod tidy`, `upgrade`, `validate`, then `upgrade` and `validate` again, which must change nothing. The staged change is uploaded as one patch. |
| `publish` | the update App, in the environment `engine-update` | Builds the engine `main` pins, applies the patch to the same commit and checks it with `update-check`. Only then is the App token minted and the branch pushed. |

Updatecli only discovers. Its manifest has no SCM of the config repository,
no action and no token, so it commits, pushes and opens nothing.

One release for the whole run: `generate` and `publish` take `discover`'s
outputs and never resolve again, and `publish` refuses a patch whose
`go.mod`, `go.sum` or caller pins name anything else.

A failed upgrade publishes nothing. `upgrade` exits 1 when it leaves a
hand-edited managed file alone (a `<file>.new`), and a failed `validate` or
a second pass that changes the tree fails the job as well: no patch is
uploaded, so `publish` does not run. That upgrade is the owner's to
[do by hand](upgrading.md#update-flow).

### What publish accepts

`publish` runs nothing of the generated checkout. The patch is data until
`update-check`, from the engine release `main` already pins, has accepted
it:

- it changes only `go.mod`, `go.sum`, the managed files and the config files
  `validate` reads, each a regular file: no other workflow, no script, no
  symlink, no `.new`; it deletes none of them but a config file a migration
  moved;
- `go.mod` requires the engine at the resolved version, keeps it a tool,
  does not replace it and has no `replace` that `main` does not have, and
  `go.sum` holds the two resolved hashes;
- every managed file carries an intact managed header of that version;
- every caller is read as YAML: each job only calls an engine workflow
  pinned to the resolved commit with its `# <version>` comment, no job has
  steps, and no caller is triggered by `pull_request_target` or
  `workflow_run`;
- every caller `main` already has keeps its `on:` as it is there, so the
  pushed branch starts no run that `main`'s callers would not start;
- every changed config file names the version in its `$schema` header;
- the config still opts in, with the updater caller and the engine ignore.

The check is made by the release before the upgrade, so it knows nothing
about what the new release renders beyond these rules. A release that
changes them (a new managed file, a new header form, a caller's triggers, a
managed file it drops) is upgraded by hand once.

### The update App

The callers are workflow files, and the workflow's own `GITHUB_TOKEN` may
not push those, so the pull request needs an identity of its own. It is a
GitHub App you create for this purpose, installed on the config repository
only, with repository permissions Contents, Pull requests and Workflows:
read and write. Never reuse the read or write App, or a personal token.

- `GHYAML_UPDATE_APP_CLIENT_ID`: the App's client ID.
- `GHYAML_UPDATE_APP_KEY`: its private key, a secret of the environment
  `engine-update` **only**. Create that environment with `main` as its only
  deployment branch. `discover` fails while the key is also a repository or
  organization secret, because then any branch's workflow could read it.

The token is minted in `publish`, right before the push, for this repository
and those three permissions only, and lasts an hour. No state, read or write
credential of the config repository reaches any job of the updater.

### Reviewing the pull request

The update App is not the owner. A pull request's plan runs the branch's
code with the read credential and the state key, so the plan run of a pull
request the owner did not start gets no secret:

- kind `user`: `ghyaml-plan-apply.yml`'s preflight step **Pull request
  started by the owner** fails for a pull request run whose actor or
  re-runner is not the repository owner (Dependabot's validate-only run and
  the approved adopt pull request are as before);
- kind `org`: the existing organization owner check fails it, unchanged.
  This path is covered by tests of the scripts; it has not been run in a
  live organization.

So the first CI run of an update pull request is red by design. Review the
diff: it should hold `go.mod`, `go.sum`, the callers, `.github/dependabot.yml`
and the config files' headers and migrations, and nothing else. Then close
and reopen the pull request. The reopening run is yours, and it plans like
any pull request of yours. Merge only a plan without unexpected changes;
nothing merges or applies by itself.

### Branches and repeated runs

The branch is `engine-update/<version>`. It is the updater's while its tip
is the one commit the updater wrote: the App's committer address and the
`Engine-Update-*` trailers, on one parent.

| Situation | What the run does |
| --- | --- |
| No branch | Pushes the commit and opens the pull request. |
| The branch holds the same patch | Nothing, even when `main` moved elsewhere. |
| `main` changed a file the upgrade touches | Regenerates the commit on the new `main` and replaces the branch with a lease on the tip it read, then says so in a comment. |
| Somebody pushed to the branch | Fails and changes nothing. Finish that upgrade yourself, or delete the branch to have it regenerated. |
| A newer release, the older pull request untouched | Opens the new one, then closes the older one and deletes its branch. |
| A newer release, the older branch has your commits | Opens the new one and leaves the older one open, with a warning. |
| The pull request for this release was closed | Does not propose that release again. Reopen it, or upgrade by hand. |
| After the merge | `go.mod` is at the release: nothing to do. |

The caller's concurrency group keeps two runs from pushing at once.

### Runner

Every job runs on `ci.runner`. In scope `public` that is a GitHub-hosted
runner already. With a self-hosted runner, `generate` runs the new engine
release there without credentials, as every later plan will with them. The
patch is an artifact of the config repository, kept for a day: it holds
lines of files that repository already holds.

## Drift and disabled schedules

The daily run plans with `--require no-changes`. GitHub disables a public
repository's scheduled workflows after 60 days without activity, silently
([GitHub docs, `schedule`](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#schedule)).
With `ci.watch` listing such workflows (for example the public config
repository's `github-as-code.yml`), the private config repository's drift run
runs `watch-workflows --secrets env` and fails (exit 1, one `error:` line
per workflow) when one is not `active`: for `disabled_inactivity` or
`disabled_manually` the line ends in the command that enables it again (`gh
workflow enable <file> -R <owner>/<repo>`), and a workflow that is not found
or not readable is an error too (the read PAT needs Actions: read on that
repository). The engine does not re-enable it (that would need Actions
write). The step passes only the read PAT: with `--secrets env`,
`watch-workflows` needs the token and nothing else (no state key).

## For engine maintainers

Every step `uses:` in the engine workflows equals a value of
`scaffold.Actions`. A Dependabot bump of a step pin must update
`scaffold.Actions` in the same pull request; the tests compare them.
