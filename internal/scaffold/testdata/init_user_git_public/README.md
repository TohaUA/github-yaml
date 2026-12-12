# GitHub configuration for example-user

This repository describes the GitHub account `example-user` in YAML. The
[github-yaml](https://github.com/TohaUA/github-yaml) engine turns it into
OpenTofu plans; the repository itself holds no `.tf` files.

| Path | What |
|---|---|
| `github-yaml.yaml` | owner, kind, `state.mode` (git), and `repos.visibility` (public: the repositories this config repo manages) |
| `op.env` | `op://` references for the credentials, never values; git-ignored here, so no vault or item name is ever committed |
| `defaults.yaml` | settings every repository inherits |
| `repos/<repo>.yaml` | one file per repository, named with GitHub's exact case |
| `dependabot-policy.yaml` | optional: the Dependabot update blocks and labels that repositories share |
| `dependabot/<repo>.yaml` | optional: one repository's own Dependabot overrides; the name must equal `repos/<repo>.yaml` exactly |
| `.state/<GITHUB_YAML_STATE_PATH>/unsupported.txt` (default `.state/unsupported.txt`) | what `export` found on GitHub but cannot model, one sorted `<stack>: <entry>` line each; `task verify` compares it with GitHub. It names Actions secrets and webhooks, so it lives in the private state repository, never here |
| `.plans/` | saved plans, `summary.txt` and the import IDs resolved at plan time (git-ignored) |
| `.state/` | the clone of the state branch (git-ignored; see "State in git") |
| `.github/workflows/` | `github-as-code.yml` (plan and apply), `rotate-state-key.yml` and `adopt.yml`: callers of the engine's reusable workflows, rendered by `upgrade` (see "CI") |

Every YAML file starts with a `# yaml-language-server: $schema=...` line, so
editors complete and check keys from the published schema; `task validate`
checks the same schemas offline. Import IDs are
never written by hand: every plan resolves them from GitHub into
`.plans/imports/`.

## Install

The engine is a public Go module, pinned by the `tool` line in `go.mod`:
`go tool github-yaml` downloads that version on first use, checked against
`go.sum` and the public checksum database. No Go settings are needed.

## Tasks

Every operation is a `task`. A task with several commands runs them in order
and stops at the first one that fails, so its exit status is the result.

| Task | Runs (in order) | 1Password prompts |
|---|---|---|
| `task validate` | `validate` | 0 |
| `task plan -- --repo R` | `plan` | 1 |
| `task apply -- --repo R` | `apply` | 1 |
| `task plan-all` | `plan-all` | 1 |
| `task apply-all` | `apply-all` | 1 |
| `task forget -- --repo R --reason transferred\|other\|moved` | `forget` | 1 |
| `task untaint -- --repo R` | `untaint` | 1 |
| `task export -- …` | `export` | 1 |
| `task unmanaged` | `unmanaged` | 0 |
| `task refresh -- --repo R` | `refresh` (a refresh-only plan) | 1 |
| `task rename -- --from A --to B` | `rename` | 1 |
| `task label-rename -- --repo R --from A --to B` | `label-rename` | 0 |
| `task rekey` | `rekey` (see "Rotate the state key") | 1 |
| `task state-push` | `state push` (see "After exit 75") | 1 |
| `task upgrade -- vX.Y.Z` | `go get -tool …@vX.Y.Z` → `go mod tidy` → `upgrade` → `validate`; then run `task verify`. `upgrade` exits 1, and the task stops before `validate`, when a managed file was edited by hand (see "Upgrade the engine") | 0 |
| `task adopt` | `validate` → `export --missing` → `plan-all --require adopt-clean` | 2 |
| `task adopt-repo -- R` | `export --repo R` → `plan --repo R --require adopt-clean` | 2 |
| `task new-repo -- R` | `new --repo R` → `plan --repo R --require creates-repo` | 1 |
| `task verify` | `unmanaged` → `plan-all --require no-changes` → `export --check-unsupported` | 2 |
| `task adopt-roundtrip` | `export --check` (adoption only, see below) | 1 |
| `task accept -- R` | `export --repo R` → `plan --repo R --require adopt-clean` | 2 |

`export`, `unmanaged`, `new` and `label-rename` read GitHub with your own `gh auth token`,
never a `GITHUB_TOKEN` from the environment: the task removes `GITHUB_TOKEN`
for the command and fails when `gh auth token` fails. `export` also opens
the private state repository before it reads anything, so its tasks run it
inside `op run --env-file=op.env` (one 1Password prompt): `op.env` supplies
`GITHUB_YAML_STATE_REPO` and the `GITHUB_TOKEN` git clones the
state with, while the API reads keep the `gh` token. `op run` resolves
the state keys in `op.env` too; `export` never decrypts state, so the task
removes `GITHUB_YAML_STATE_KEY` and `GITHUB_YAML_STATE_KEY_NEXT` before it
starts. `plan`, `plan-all`, `refresh`, `forget` and `untaint` use
the PAT in `op.env` (the task removes `GH_TOKEN`, which the CLI would prefer),
so preflight, import resolution and the expiry warning use the token
OpenTofu uses. Each prompting task plays a sound before
its 1Password prompt where `afplay` exists (macOS); be at the machine to
approve it.

### Exit codes

The CLI exits 0 on success, 1 when a gate or check fails or `upgrade`
left a hand-edited managed file alone, 75 when an apply
stopped mid-way or the state is locked, and 2 on any other error. When
`plan-all` hits several errors, the code is 1 if any gate failed; else 75
if every error is temporary; else 2. Plain
`task` reports every failing command as exit 201; `task -x` passes the
command's own code through ([go-task exit codes](https://taskfile.dev/docs/reference/cli#exit-codes)).

### Gates

- `--require adopt-clean`: the plan only imports, or changes nothing; no
  creates, updates or deletes, and no live object missing from the YAML.
- `--require no-changes`: the plan changes no resource (output-only changes
  pass), no live object is missing from the YAML, and the token the CLI
  checks does not expire within 14 days (`token expires <YYYY-MM-DD>; rotate it`).
- `--require creates-repo`: the plan creates the repository, imports
  nothing, deletes nothing, and finds no live object missing from the YAML.

A stack that fails its gate has its saved plan deleted, so `apply` and
`apply-all` cannot apply anything from that run; only a failure of the token
expiry check alone keeps the plan. Never edit YAML to make a
gate pass, and never rerun a step to see whether it passes: follow the
matching runbook entry below.

## Runbook

"Owner go" means the owner reads the plan printed by the step before and
decides; nothing is applied without it. Commit a file written by `export`,
`new` or `accept` only after its apply has exited 0.

### First adoption

Run once, after `init` and after the `op://` references are in `op.env`.

State is in git, and the engine finds this repository through its `origin`
remote (or `GITHUB_REPOSITORY`), so first create it on GitHub and push it
(owner go). The state goes to the separate private repository that
`GITHUB_YAML_STATE_REPO` names, which must exist already. This repository
may start private (see "CI").

```sh
git init -b main && git add -A && git commit -m "init"
gh repo create <owner>/<name> --private --source . --push
```

The push to `main` starts `github-as-code.yml` before any CI secret is set,
so that first run fails in its preflight with `GHYAML_READ_TOKEN is empty`;
this is expected, and CI runs need the secrets and environments that
"CI" lists.

```sh
task validate
task adopt                           # writes every missing repos/<repo>.yaml, then plans every stack adopt-clean
# settle every `unsupported:` line it printed; owner go
task -x apply-all
task adopt-roundtrip                 # must exit 0 before any edit
git add -A && git commit -m "adopt"
task verify
```

### Add a repository

```sh
task new-repo -- web                 # refuses if web exists on GitHub
# owner go
task -x apply -- --repo web
git add repos/web.yaml && git commit -m "repos: add web"
task verify
```

If `new-repo` fails at its plan, `repos/web.yaml` is already written and
`new-repo` refuses to run again. Fix the cause, then continue with
`task plan -- --repo web --require creates-repo`.

### Change a setting

```sh
# edit repos/web.yaml
task plan -- --repo web
# owner go
task -x apply -- --repo web
git commit -am "repos/web: <what changed>"
task verify
```

### Archive a repository

```sh
# set `archived: true` in repos/web.yaml
task plan -- --repo web
# owner go
task -x apply -- --repo web
git commit -am "repos/web: archive"
task verify
```

This is how a repository is retired here: github-yaml never deletes one.
The engine's repository module sets `archive_on_destroy = true`, and a plan
that deletes or replaces a repository fails its stack and is never applied.
Deleting `repos/web.yaml` does not retire it: nothing manages the
repository then, and the next plan fails until the file is back.
Deleting or transferring a repository is a manual owner action on GitHub.

### Rename a repository

Rename it on GitHub first (Settings, Repository name; owner go). A
repository that is not archived has a Dependabot alerts resource (and
perhaps a Pages one) that the next plan reads by the new name, so `rename`
refuses, changing nothing, until GitHub answers to that name with the
repository ID in state.

```sh
task rename -- --from web --to site  # moves the state, repos/web.yaml, dependabot/web.yaml and its unsupported.txt lines
task plan -- --repo site
# owner go
task -x apply -- --repo site
git commit -m "repos: rename web to site"
task verify
```

`rename` also moves the repository's `dependabot/web.yaml` when it has one, and its `unsupported.txt` lines, so `verify`
sees no stale baseline. It moves the state before the plan; if the owner says
no, rename the repository back on GitHub and undo it before committing:

```sh
task rename -- --from site --to web
git rm -f renamed/web.yaml renamed/site.yaml
```

### Retire a repository

The repository must have left this owner first: transfer or delete it on
GitHub (owner go). `forget` refuses while it still resolves under `example-user`.

```sh
task forget -- --repo web --reason transferred   # or --reason other; --new-location owner/repo is optional
git add -A repos forgotten && { test ! -e unsupported.txt || git add unsupported.txt; } && { test ! -e dependabot || git add -A dependabot; }
git commit -m "repos: forget web"
task verify
```

`forget` also removes the repository's `unsupported.txt` lines and its `dependabot/web.yaml`.

### Upgrade the engine

The `tool` line in `go.mod` is the only version pin: the CLI, the OpenTofu
modules, the provider lock, the OpenTofu version (`.opentofu-version`, which
CI installs) and the schemas move together. By hand:

```sh
task upgrade -- vX.Y.Z               # go get, go mod tidy, upgrade, validate
task verify
git status --short                   # the owner reads what the upgrade changed
git add -A && git commit -m "engine: vX.Y.Z"
```

`upgrade` runs the YAML migrations (among them, `repositories:` entries in
`dependabot-policy.yaml` move to `dependabot/<repo>.yaml`; those new files are
untracked, so commit with `git add -A`) and rewrites the `$schema` header of
every YAML file. It also re-renders the files it manages from
`github-yaml.yaml`: the workflows in `.github/workflows/`, pinned to the
commit of the new release, and `.github/dependabot.yml`. It needs the
network to resolve that commit. A managed file that is missing is written
again, so a workflow that is new in a release arrives as an untracked file:
commit with `git add -A`, since `git commit -a` would leave it out.

If a managed file was edited by hand, `upgrade` leaves it, writes the new
render beside it as `<file>.new`, prints `conflict: <file>: hand-edited` and
exits 1; `task upgrade` stops there, before `validate`. A managed file
cannot keep a hand edit. Replace it with the render and run the task again:

```sh
mv .github/workflows/github-as-code.yml.new .github/workflows/github-as-code.yml
task upgrade -- vX.Y.Z               # exits 0 now
```

Running the task again without replacing the file gives the same conflict.
A runner change belongs in `ci.runner` in `github-yaml.yaml`; `upgrade`
then re-renders the workflows.

Dependabot opens a `gomod` pull request for each engine release; it changes
only `go.mod` and `go.sum`, so its CI fails the engine-version check: the
workflows still pin the old release. Check out its branch and run the same
steps with the version it names, so the YAML migrations and the `$schema`
headers move too, and the workflows with them; push, then merge it.

If `task verify` fails at `plan-all` after an upgrade, the new release plans
changes:

```sh
task plan-all
# owner go
task -x apply-all
task verify
```

If `upgrade` stops with `the $schema headers name main`, the files were
written by a development build: run `go tool github-yaml upgrade --from vX.Y.Z`
with the release they match, then `task validate`.

To roll back, revert the upgrade commit (`git revert <commit>`): it restores
`go.mod`, `go.sum`, the `$schema` headers, `ci:` in `github-yaml.yaml` and the
workflows together. Pinning the previous version in `go.mod` alone is
not a rollback: `upgrade` does not go down (`downgrades are not
supported`), and every CI job fails its engine-version check while the
workflows pin the newer release. The revert is safe until something has been
applied with the newer release: what was applied stays on GitHub and in the
state, and that release's upgrade notes say whether the older engine still
reads the state.

### Adopt a repository created in the UI

```sh
task adopt-repo -- web               # refuses if repos/web.yaml exists
# owner go
task -x apply -- --repo web
git add repos/web.yaml && git commit -m "repos: adopt web"
task verify
```

If `adopt-repo` fails at its plan, `repos/web.yaml` is already written, so
`adopt-repo` cannot be rerun. Fix the cause, then continue with
`task plan -- --repo web --require adopt-clean`.

### Drift: revert

GitHub was changed by hand; put it back to the YAML.

```sh
task plan-all
# owner go
task -x apply-all
task verify
```

An object added on GitHub that the YAML does not name is not removed by
this; `verify` then prints `live, not in YAML:` and "Keep or remove an object
added in the UI" applies.

### Drift: accept live state

GitHub was changed by hand; take the change into the YAML.

```sh
task accept -- web
git diff                             # the owner reads it
# owner go
task -x apply -- --repo web
git commit -am "repos/web: accept live state"
task verify
```

The apply is always run: when the accepted state includes a live object not
yet in state, the accept plan imports it, and `verify` fails until that
import is applied; a plan with no changes applies nothing. `accept` rewrites
the whole file, so hand edits and keys inherited from `defaults.yaml` in
that file are replaced; read `git diff` before committing.

### Keep or remove an object added in the UI

`task verify` printed `  live, not in YAML: rulesets[hotfix]`. To keep it:

```sh
task accept -- web
git diff                             # the owner reads it
# owner go
task -x apply -- --repo web
git commit -am "repos/web: keep ruleset hotfix"
task verify
```

To remove it, first take it into the YAML and the state, then delete it:

```sh
task accept -- web
# owner go
task -x apply -- --repo web
# delete rulesets.hotfix from repos/web.yaml
task plan -- --repo web              # shows exactly one destroy
# owner go
task -x apply -- --repo web
git commit -am "repos/web: remove ruleset hotfix"
task verify
```

### After exit 75

Exit 75 is seen with `task -x`; plain `task` reports 201. The stderr line
tells the cases apart.

- `stopped mid-way`: an apply was interrupted after GitHub writes began, so
  GitHub may be partly changed. It is never retried blind. If the same
  run also printed `state not pushed`, follow that entry first. Single stack:

  ```sh
  task plan -- --repo web
  # owner go
  task -x apply -- --repo web
  task verify
  ```

  After `apply-all`:

  ```sh
  task plan-all
  # owner go
  task -x apply-all
  task verify
  ```

- `state not pushed`: GitHub was changed and the new state is committed in
  `.state/`, but the push to the state branch failed. Never delete or edit
  `.state/` now, and never plan or apply again first: a fresh clone would
  read the old state. Push the commit as it is, without applying anything:

  ```sh
  task -x state-push                   # retries the push of what .state/ holds
  task verify
  ```

  If the push is refused with `state moved`, another run pushed the same
  state file in between; that needs the owner's judgment (compare both runs
  before going on).

  In CI the apply job's "Push state" step failed. This repository's
  artifacts are public, so the job uploads no state, not even encrypted:
  the new state is gone with the runner, and the state branch in the state
  repository (the `GHYAML_STATE_REPO` secret) still holds the state from
  before the run, while GitHub was changed. Rerunning the job does not help.
  From a local clone, plan against that older state and review it as for a
  first adoption (owner go before each apply):

  ```sh
  task plan-all                        # objects the run created are imported or show as creates
  # owner go
  task -x apply-all
  task verify
  ```

  A create of an object GitHub already has fails; adopt it as in "Adopt a
  repository created in the UI" or "An object was recreated in the UI".

- `state locked by another run`: nothing was changed. The state is a local file in
  `.state/`, and OpenTofu's lock on it is an operating-system file lock held
  only while the process that took it runs (a `.lock.info` file left behind
  by a killed run does not block). So another github-yaml run on this
  machine is active: wait for it to end and rerun the same command. Never
  remove the lock by hand. In CI each job runs on its own runner, and the
  `state` concurrency group runs one state-writing job (an apply or a
  rekey) at a time, so CI never sees this.

### An object was recreated in the UI

A ruleset or deploy key deleted and re-created on GitHub fails the plan with
`was recreated on GitHub`. A re-created classic branch protection shows, in
an ungated `task plan`, as a create of
`module.repository.github_branch_protection.this[<pattern>]`, and every
`--require` gate fails on it. Both are fixed the same way:

```sh
task refresh -- --repo web           # a refresh-only plan
# owner go
task -x apply -- --repo web
task plan -- --repo web --require adopt-clean
# owner go
task -x apply -- --repo web
task verify
```

The adopt-clean plan imports the live object under its new ID, so `task
verify` fails until that apply runs. Never remove the object from state by hand.

### PAT rotation

This config repo has two fine-grained PATs, never one token for both jobs:

- **read**: the repository secret `GHYAML_READ_TOKEN`, used by the
  preflight, plan and drift jobs. Read permissions, except Contents: read
  and write, which GitHub requires to show merge settings.
- **write**: the environment secret `GHYAML_WRITE_TOKEN` of each apply
  environment, and the 1Password field the `GITHUB_TOKEN` line of `op.env`
  references (local runs apply with it).

Repository permissions, from GitHub's "Permissions required for
fine-grained personal access tokens"
(<https://docs.github.com/en/rest/authentication/permissions-required-for-fine-grained-personal-access-tokens>,
read 2026-11-29) for the REST endpoints the engine calls, and "Managing your
personal access tokens" for git push (Contents write):

| Permission | read PAT | write PAT | For |
|---|---|---|---|
| Metadata | read | read | repositories, collaborators, rulesets, private vulnerability reporting |
| Administration | read | read and write | repository settings, branch protection, rulesets, collaborators and invitations, deploy keys, environments, Actions permissions, fork pull request approval, vulnerability alerts, Dependabot security updates, code scanning default setup |
| Actions | read | read | environments and their deployment branch policies |
| Contents | read and write (GitHub shows merge settings only to contents:write) | read and write | merge settings, the state branch (the write PAT pushes it; the read PAT pushes the unsupported baseline `adopt.yml` exports), `.github/dependabot.yml` |
| Issues (or Pull requests) | read | read and write | labels |
| Pages | read (only when a repository sets pages) | read and write (only when a repository sets pages) | GitHub Pages sites |
| Variables | read | read and write | Actions variables |

Neither PAT needs Secrets or Webhooks: the CI adopt job runs `export` with
the READ PAT, and what that token cannot read is recorded as `unreadable`,
never as a change. The scaffolded Taskfile runs `export` with the
operator's gh token as `GH_TOKEN`, which the CLI prefers over
`GITHUB_TOKEN`, and that token sees Actions secret names and webhooks.

A missing permission fails a call with 403, and GitHub names the permission
it wanted in the response header `X-Accepted-GitHub-Permissions`. Contents
write is the exception: without it GitHub answers 200 but leaves out the
merge settings, so the plan would update every repository; the preflight
fails instead with `the token cannot see merge settings`.

Each PAT's repository selection is set on GitHub, never in this repository.
The owner regenerates each PAT with the same permissions and selection, then
stores it (owner go):

```sh
gh secret set GHYAML_READ_TOKEN                     # prompts for the value
gh secret set GHYAML_WRITE_TOKEN --env apply
gh secret set GHYAML_WRITE_TOKEN --env apply-review
# write PAT: also into the 1Password field op.env references; op.env does not change
```

GitHub reports each new expiry date itself. Then:

```sh
task verify                          # the write PAT: must exit 0 with no expiry warning
gh workflow run github-as-code.yml   # the read PAT: its plan job must pass
```

### Unsupported baseline changed

`task verify` failed at `export --check-unsupported`, which printed
`+ <line>` / `- <line>`. To leave the object unmanaged on purpose:

```sh
task export -- --check-unsupported --update
task -x state-push                   # the baseline lives in the state repository
task verify
```

To remove it instead, remove it on GitHub (owner go), then `task verify`.

### Round trip after adoption

```sh
task adopt-roundtrip                 # export --check: re-export equals the committed YAML
```

It is valid only between the adoption apply and the first edit; never after
an edit, `new-repo`, archive, slimming into `defaults.yaml` or an
upgrade. The day-2 gate is `task verify`.

### Repositories excluded from adoption

An empty repository (one with no first commit) stays out of this config repo
until it has a commit. `export` skips it, writing no file and no
unsupported line, and prints `skipped R: empty repository: push a first
commit before adopting`; `task adopt` then plans the other repositories
only. `task adopt-repo -- R` fails on it with the same message. `task unmanaged` lists it as `empty (not adoptable yet): R` and does
not fail on it, so `task verify` checks the rest.

Once `R` has a commit, adopt it with "Adopt a repository created in the UI".

### Flip a repository's visibility

This config repo manages public repositories only
(`repos.visibility: public`); the other visibility belongs to the owner's other config
repo. The flip itself is done outside the engine, then the repository
moves from the source config repo to the target one:

```sh
# owner go
gh repo edit example-user/web --visibility <public|private> --accept-visibility-change-consequences
# in the target config repo:
task adopt-repo -- web               # an import-only plan
# owner go
task -x apply -- --repo web
# adopt-repo writes repos/web.yaml with no Dependabot selection, so carry it over:
#   copy dependabot.ecosystems from the source repos/web.yaml into the target one,
#   and copy dependabot/web.yaml if the source has it
task plan -- --repo web              # a Dependabot change shows here
# owner go: apply it if the plan shows a Dependabot change
git add repos/web.yaml && { test ! -e dependabot/web.yaml || git add dependabot/web.yaml; } && git commit -m "repos: adopt web"
# in the source config repo (its plan now refuses web: live visibility out of scope):
task forget -- --repo web --reason moved
git add -A repos forgotten && { test ! -e dependabot || git add -A dependabot; } && git commit -m "repos: web moved to the other config repo"
task verify                          # in both config repos
```

`forget --reason moved` checks that the live visibility is outside the
source's scope, instead of checking that the repository is gone. In a
`public` config repo it writes no tombstone and no `forgotten/` state copy.

### State in git

State is in git (`state.mode: git`), encrypted, and never on disk in
plaintext outside a temporary directory the engine removes.

- **Where.** A separate private repository, named only by
  `GITHUB_YAML_STATE_REPO` (the `GHYAML_STATE_REPO` secret in CI, an `op://`
  reference in `op.env` locally), never by a file here; branch `tfstate`.
  The engine refuses a state repository that is this repository or is
  public. The unsupported baseline lives there too
  (`.state/<GITHUB_YAML_STATE_PATH>/unsupported.txt`, default
  `.state/unsupported.txt`) and is pushed with the state.
  `GITHUB_YAML_STATE_BRANCH` and `GITHUB_YAML_STATE_PATH` override the branch
  and the directory inside it, for the runs whose environment sets them:
  the workflows in `.github/workflows/` set neither, so CI keeps `tfstate`
  and `.` until both workflows set the same values as local runs. A missing branch is started as an orphan
  branch with a README on the first run and pushed with the first state
  write.
- **The clone.** Every command that reads state clones the branch into the
  git-ignored `.state/`. A command that wrote state commits only the state
  files it changed and the baseline, on success and on
  failure, and pushes; it never force-pushes. `plan` never pushes.
- **Encryption.** Always on: `GITHUB_YAML_STATE_KEY` is `<key-id>:<passphrase>`
  (`key-id` matches `^[a-z][a-z0-9-]{0,31}$`: a lower-case letter first,
  then up to 31 of `a-z`, `0-9` and `-`, so a date such as `2026-12` is
  refused; the passphrase at least 32 characters, without `${` or `%{`,
  which OpenTofu reads as template sequences, for example from
  `openssl rand -base64 33`), kept in 1Password. The engine builds
  OpenTofu's encryption settings from it at run time; no key material is
  in any file. Keep every retired key: old
  state commits need it.
- **Locking.** There is no state lock to clear: CI runs one state-writing
  job at a time (the apply job and the rekey job share the concurrency
  group `state`; plans stay out of it), and `apply` refuses a stack whose
  state file changed since its plan (`state moved since plan: repos/<r>`;
  plan again). GitHub keeps one pending run or job per concurrency group and
  cancels the older pending one when a newer one queues; it never cancels
  the one that is running. So a pending run on `main` is replaced by a newer
  one (a newer push applies both changes, a scheduled run only plans), and a
  pending apply or rekey job is replaced by the next one. A cancelled
  push-to-main run is re-run with `gh workflow run github-as-code.yml`, and
  a cancelled run started by hand is started again with the same inputs
  (`approve_digest`, or `gh workflow run rotate-state-key.yml` with
  `purge_history`); until the merged change is applied, the daily drift run
  fails on it.
  `--lock-timeout` and `backend.lock` are for S3 state only.
- **History** is the state backup. It is purged only after a suspected key
  leak.

### Rotate the state key

Yearly, or on suspicion of a leak. `rekey` reads each state file with the
next key, falling back to the current one, and writes it with the next key.
Only `rekey` reads the next key: from the moment it pushes until step 3
swaps the key, every other run, in CI and locally, fails with `state key:
cannot decrypt state with key "<old-id>"` (push applies, pull request
plans, the daily drift run, `task plan`). Do step 3 right after a
successful rekey. A local `rekey` refuses a `.state/` clone that holds
commits the remote lacks; run `task -x state-push` first.

1. The owner creates the next key, `<new-key-id>:<passphrase>` with a new
   id, in 1Password.
2. In CI (owner go): set it as `GHYAML_STATE_KEY_NEXT`, then run the
   rotation from `main`:

   ```sh
   gh secret set GHYAML_STATE_KEY_NEXT
   gh workflow run rotate-state-key.yml
   ```

   It prints only `rekeyed=<n> failed=<n>` and fails when any file failed.
   Locally instead: uncomment `GITHUB_YAML_STATE_KEY_NEXT` in `op.env`, then
   `task -x rekey`.

   If `failed` is not 0, or it fails for another reason, do not swap the
   keys (step 3): the files that did rekey are already pushed, the others
   still need the current key. Fix the cause and run the rekey again until
   it prints `failed=0`; it reads each file with the next key first and
   falls back to the current one, so the rekeyed files open too.
3. Finish: `GITHUB_YAML_STATE_KEY` becomes the next value (the id moves
   with the key): `gh secret set GHYAML_STATE_KEY` with the
   next value, `gh secret delete GHYAML_STATE_KEY_NEXT`, and the same in
   1Password for `op.env`. Keep the retired key.
4. `rekey` has already reopened every state file, `forgotten/` included,
   with the new key alone; `task verify` now confirms the stacks plan with
   it.
5. Write the rotation date in the state repository's README.

### After a suspected key leak

Rotate the state key, and while the next key is still separate, replace
the state branch history with one commit of the current files, so old
commits encrypted with the leaked key are gone from the branch. The owner's
explicit go is needed each time.

In step 2 of "Rotate the state key", run the rotation with the purge:

```sh
# owner go: the one force push in this runbook, on the state branch only
gh workflow run rotate-state-key.yml -f purge_history=true
```

After the rekey, its step `FORCE PUSH tfstate` pushes one commit of the
state files, `unsupported.txt`, `README.md` and `.gitignore` over the
state branch. It is leased on the commit the rekey pushed: when another run
pushed state since, it fails and purges nothing; run it again. Then finish
the rotation (step 3).

After the purge, delete `.state/` in every local checkout of this config
repo: it holds the old history, encrypted with the leaked key, and the next
command would try to rebase it onto the new branch and fail with `state
moved: … changed on the remote too`. It holds nothing unpushed unless a
`task state-push` was pending; check first:

```sh
git -C .state status --short
git -C .state log --oneline "refs/remotes/origin/$(git -C .state symbolic-ref --short HEAD).."   # both empty: nothing unpushed
rm -rf .state
```

### CI

The workflows in `.github/workflows/` are thin callers that `upgrade`
renders and owns (do not edit them: change `ci:` in `github-yaml.yaml` and
run `go tool github-yaml upgrade`). The jobs run in the engine's reusable
workflows, pinned to the commit of the engine release in `go.mod`, on the
runner in `ci.runner`. The full reference (inputs, secrets, the gating
table, the adopt flow, the digest) is
[docs/ci.md](https://github.com/TohaUA/github-yaml/blob/v0.1.0/docs/ci.md).

- **Preflight**, every run: a pull request must come from this repository, a
  run started by hand must be started by the owner, the engine version in
  `go.mod` must match the workflow's, `GHYAML_READ_TOKEN` must be set, and
  the repository may have no collaborator besides its owner. The plan job
  checks the state secrets and the apply job the write token before using
  them. The preflight does
  not see GitHub App installations: no GitHub App with Contents or Workflows
  write may be installed on this repository or the state repository.
  Dependabot runs get no Actions secrets, so they only validate.
- **Plan** (read PAT): `validate`, then `plan-all --classify`; a pull
  request plans only the stacks its changed files feed (`changed --base
  HEAD^1`), and pushes, dispatches and the daily run plan every stack. The
  log shows
  stack names, counts, class and gate results only, then
  `retries: <n>, waited: <d>` and `digest: sha256:<hex>`, and ends with
  `changes=<true|false> class=<safe|unsafe> digest=<hex>`. The digest is a
  hash of what each stack changes (address, action, a redacted hash of the
  new values) and of the state it planned against; `.plans/summary.txt`
  ends with it as `# digest: sha256:<hex>`. Each stack is `class=safe` or
  `class=unsafe(<reasons>)`: deletes,
  replaces, forgets, a shrinking label set, a lowered or removed ruleset or
  one whose rules, conditions or bypass list loosen, a loosened branch
  protection, archiving, a visibility change, a removed collaborator, a
  grant raised to admin or maintain, a loosened `community` value,
  Dependabot alerts turned off (`alerts-disabled`), and any
  change to a config or state repository are unsafe: this config repo, its
  state repository.
- **Apply** (`main` only, when the plan has changes): a safe plan applies in
  environment `apply`. An unsafe plan applies in environment `apply-review` once
  this repository is public (its required reviewer is the owner; leave
  Prevent self-review off, or the owner can never approve); while it is
  still private, it is held like in a private repository: the run prints its
  digest and the command below.

  ```sh
  gh workflow run github-as-code.yml --ref main -f approve_digest=<hex>   # owner go
  ```

  The apply job plans again and applies only when that plan's digest equals
  the one approved (and, for any run, the plan job's), then runs
  `apply-all` with the write PAT. It pushes the state in a final step that
  always runs; see "After exit 75" (`state not pushed`) when that step fails.
  `ci.unsafe: auto` is refused in scope `public`: an unsafe plan here keeps
  its reviewer.
- **Drift**: a daily run plans with `--require no-changes` and never
  applies; any change fails it ("Drift: revert" or "Drift: accept live
  state"). With `ci.watch`, it also reports a watched workflow that GitHub
  disabled (a public repository's schedule stops after 60 days without
  activity).
- **Adopt**: `adopt.yml`, started by hand by the owner with repository names
  (or `missing`), exports them with the read PAT, plans them adopt-clean and
  opens a pull request with the files and the plan summary. GitHub holds that
  pull request's CI until the owner selects "Approve workflows to run".

  In scope public its logs, step summary and artifact may be public: the
  logs and the summary carry repository names and counts, the artifact the
  adopted `repos/*.yaml` and the plan summary. The unsupported baseline
  stays as `unsupported.txt` in the state repository (`GHYAML_STATE_REPO`),
  never in this repository, the artifact or the pull request: `export`
  commits it there without pushing, and once the plan is adopt-clean,
  `state push --baseline-only` pushes it with the read PAT. A run that is
  not adopt-clean pushes nothing. So the read PAT needs Contents read and
  write on the state repository.
- **Queueing**: runs on the same ref wait for each other, and the apply and
  rekey jobs wait for each other; a pending run or job can be cancelled by a
  newer one, so check that a merge's run applied (see "State in git",
  Locking).

`rotate-state-key.yml` starts with the same preflight and is described in
"Rotate the state key".

The owner sets up, once (owner go): the repository secrets
`GHYAML_READ_TOKEN` and `GHYAML_STATE_KEY` and
`GHYAML_STATE_REPO`; the environments `apply` and
`apply-review` (required reviewer: the owner; for Prevent self-review,
leave it off), deployable from `main` only, each with the
secret `GHYAML_WRITE_TOKEN`. The preflight of `github-as-code.yml` and
`rotate-state-key.yml` reads `apply-review` with the read PAT (Actions:
read) and fails the run when the environment is missing (`this
repository is public and has no environment apply-review`), has no required
reviewer (`the environment apply-review has no required reviewer`) or
cannot be read (`cannot read the environment apply-review with
GHYAML_READ_TOKEN`): an unsafe plan and a state key rotation run there, and
the reviewer is their only review. GitHub Free configures environments only for
public repositories, so CI from a private config repo needs GitHub Pro
(<https://docs.github.com/en/actions/how-tos/deploy/configure-and-manage-deployments/manage-environments>). For `adopt.yml`, Settings,
Actions, "Allow GitHub Actions to create and approve pull requests" (without
it, the run prints a compare link instead of opening the pull request).
GitHub refuses secret names that start with `GITHUB_`, so each secret is
mapped onto the variable the engine reads (`GITHUB_TOKEN`,
`GITHUB_YAML_STATE_KEY`, `GITHUB_YAML_STATE_KEY_NEXT`,
`GITHUB_YAML_STATE_REPO`). The preflight lists this repository's
collaborators with the workflow's own `GITHUB_TOKEN`, not the read PAT, and
fails closed when it cannot. The read PAT needs this repository in
its selection only while `repos/` manages it or `ci.watch` names one of its
workflows, and the state repository, with Contents read and write, for
`adopt.yml`'s baseline push. Whenever
the owner checks collaborators, they also check the GitHub App
installations (Settings, GitHub Apps) of this repository and the state
repository: none may have Contents or Workflows write.
