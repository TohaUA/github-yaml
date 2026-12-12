# GitHub configuration for acme-org

This repository describes the GitHub organization `acme-org` in YAML. The
[github-yaml](https://github.com/TohaUA/github-yaml) engine turns it into
OpenTofu plans; the repository itself holds no `.tf` files.

| Path | What |
|---|---|
| `github-yaml.yaml` | owner, kind, `state.mode` (git), and `repos.visibility` (all: the repositories this config repo manages) |
| `op.env` | `op://` references for the credentials, never values |
| `defaults.yaml` | settings every repository inherits |
| `repos/<repo>.yaml` | one file per repository, named with GitHub's exact case |
| `dependabot-policy.yaml` | optional: the Dependabot update blocks and labels that repositories share |
| `dependabot/<repo>.yaml` | optional: one repository's own Dependabot overrides; the name must equal `repos/<repo>.yaml` exactly |
| `org/` | `org.yaml`, `members.yaml`, `teams.yaml`, `runner-groups.yaml`, and optionally `custom-properties.yaml` and `rulesets.yaml` (each authoritative when present) |
| `unsupported.txt` | what `export` found on GitHub but cannot model, one sorted `<stack>: <entry>` line each; `task verify` compares it with GitHub |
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
| `task plan -- --repo R` / `-- --org` | `plan` | 1 |
| `task apply -- --repo R` / `-- --org` | `apply` | 1 |
| `task plan-all` | `plan-all` | 1 |
| `task apply-all` | `apply-all` | 1 |
| `task forget -- --repo R --reason transferred\|other\|moved` | `forget` | 1 |
| `task untaint -- --repo R` | `untaint` | 1 |
| `task export -- …` | `export` | 0 |
| `task unmanaged` | `unmanaged` | 0 |
| `task refresh -- --repo R` / `-- --org` | `refresh` (a refresh-only plan) | 1 |
| `task rename -- --from A --to B` | `rename` | 1 |
| `task label-rename -- --repo R --from A --to B` | `label-rename` | 0 |
| `task rekey` | `rekey` (see "Rotate the state key") | 1 |
| `task state-push` | `state push` (see "After exit 75") | 1 |
| `task upgrade -- vX.Y.Z` | `go get -tool …@vX.Y.Z` → `go mod tidy` → `upgrade` → `validate`; then run `task verify`. `upgrade` exits 1, and the task stops before `validate`, when a managed file was edited by hand (see "Upgrade the engine") | 0 |
| `task adopt` | `validate` → `export --missing` → `plan-all --require adopt-clean` | 1 |
| `task adopt-repo -- R` | `export --repo R` → `plan --repo R --require adopt-clean` → `plan --org --require no-changes` | 2 |
| `task new-repo -- R` | `new --repo R` → `plan --repo R --require creates-repo` | 1 |
| `task verify` | `unmanaged` → `plan-all --require no-changes` → `export --check-unsupported` | 1 |
| `task adopt-roundtrip` | `export --check` (adoption only, see below) | 0 |
| `task accept -- R` | `export --repo R` → `plan --repo R --require adopt-clean` | 1 |
| `task accept-org` | `export --org` → `plan --org --require adopt-clean` | 1 |

`export`, `unmanaged`, `new` and `label-rename` read GitHub with your own `gh auth token`,
never a `GITHUB_TOKEN` from the environment: the task removes `GITHUB_TOKEN`
for the command and fails when `gh auth token` fails. `plan`, `plan-all`, `refresh`, `forget`, `untaint`, `apply`,
`apply-all`, `rekey`, `state push` and `rename` get the `gh` token as `GITHUB_TOKEN`
(the task removes `GH_TOKEN`): the CLI's own reads (preflight, import
resolution, forget's and untaint's checks) use it, and git clones and pushes the state
branch with it, so the token needs Contents read and write on this
repository and `read:org` (and `admin:org_hook` for `export --org`). Exporting
the organization's repositories also reads its runner groups, which needs
`admin:org` on a classic PAT or OAuth token, or the organization "Self-hosted
runners" read permission on a fine-grained token or GitHub App. OpenTofu itself authenticates only as the
organization's GitHub App from `op.env`. GitHub shows a repository's merge
settings only to a token with Contents read and write, so the App needs the
repository permission Contents: read and write (a fine-grained `gh` token
too; a classic one with `repo` sees them); without it every plan updates
every repository's merge settings. Each prompting task plays a sound before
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

### Org check

The org stack reads `runner_group` and `archived` from every
`repos/<repo>.yaml` and `runner_group` from `defaults.yaml`. Every procedure
that changes a repository file runs, after the repository's apply:

```sh
task plan -- --org --require no-changes
```

If it fails on resource changes:

```sh
task plan -- --org
# owner go
task -x apply -- --org
```

### First adoption

Run once, after `init` and after the `op://` references are in `op.env`.

State is in git, and the engine finds this repository through its `origin`
remote (or `GITHUB_REPOSITORY`), so first create it on GitHub and push it
(owner go). Its `tfstate` branch holds the state, and the engine refuses a
public state repository.

```sh
git init -b main && git add -A && git commit -m "init"
gh repo create <owner>/<name> --private --source . --push
```

```sh
task validate
task export -- --org --protected-admins <login>[,<login>]   # admins that may never be removed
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
task plan -- --org --require no-changes   # Org check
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
task plan -- --org --require no-changes   # Org check
git commit -am "repos/web: <what changed>"
task verify
```

### Archive a repository

```sh
# set `archived: true` in repos/web.yaml
task plan -- --repo web
# owner go
task -x apply -- --repo web
task plan -- --org --require no-changes   # Org check
git commit -am "repos/web: archive"
task verify
```

This is how a repository is retired here: github-yaml never deletes one.
The engine's repository module sets `archive_on_destroy = true`, and a plan
that deletes or replaces a repository fails its stack and is never applied.
Deleting `repos/web.yaml` does not retire it: nothing manages the
repository then, and the next plan fails until the file is back.
Deleting or transferring a repository is a manual owner action on GitHub.
Organization owners keep it to themselves by turning off "Allow members to
delete or transfer repositories for this organization" (Settings, Member
privileges); github-yaml does not manage that setting.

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
GitHub (owner go). `forget` refuses while it still resolves under `acme-org`.

```sh
task forget -- --repo web --reason transferred   # or --reason other; --new-location owner/repo is optional
task plan -- --org --require no-changes          # Org check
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
git add repos/web.yaml unsupported.txt && git commit -m "repos: adopt web"
task verify
```

If `adopt-repo` fails at its last line (`plan --org --require no-changes`),
`repos/web.yaml` is already written, so `adopt-repo` cannot be rerun.
Continue with:

```sh
# owner go
task -x apply -- --repo web
task plan -- --org
# owner go
task -x apply -- --org
git add repos/web.yaml unsupported.txt && git commit -m "repos: adopt web"
task verify
```

If it fails earlier, at its repository plan, continue with
`task plan -- --repo web --require adopt-clean` once the cause is fixed.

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
task plan -- --org --require no-changes   # Org check: accept may change runner_group or archived
git commit -am "repos/web: accept live state"
task verify
```

The apply is always run: when the accepted state includes a live object not
yet in state, the accept plan imports it, and `verify` fails until that
import is applied; a plan with no changes applies nothing. `accept` rewrites
the whole file, so hand edits and keys inherited from `defaults.yaml` in
that file are replaced; read `git diff` before committing.

For the org files:

```sh
task accept-org
git diff                             # the owner reads it
# owner go
task -x apply -- --org
git commit -am "org: accept live state"
task verify
```

### Keep or remove an object added in the UI

`task verify` printed `  live, not in YAML: rulesets[hotfix]`. To keep it:

```sh
task accept -- web
git diff                             # the owner reads it
# owner go
task -x apply -- --repo web
task plan -- --org --require no-changes   # Org check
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

A member, team or runner group: keep it with

```sh
task accept-org
git diff                             # the owner reads it
# owner go
task -x apply -- --org
git commit -am "org: keep <login>"
task verify
```

or remove it: run `task accept-org`, owner go, `task -x apply -- --org`, then
follow "Remove a member, team or runner group".

### Add a member, team or runner group

```sh
# add the login to org/members.yaml (or the team, or the runner group)
task plan -- --org                   # a warning names any login that adds a paid seat
# owner go
task -x apply -- --org
git commit -am "org: add <login>"
task verify
```

### Remove a member, team or runner group

```sh
# delete the login from org/members.yaml (or the team, or the runner group)
task plan -- --org                   # shows the delete
# owner go
task -x apply -- --org
git commit -am "org: remove <login>"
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

The expiry gate checks your own `gh` token; the organization's GitHub App
does not expire. Renew the token with `gh auth login` (or regenerate the PAT
`gh` uses, with `read:org` and `admin:org_hook`, plus `admin:org` to export
repositories). `op.env` does not change.
Then:

```sh
task verify                          # must exit 0 with no expiry warning
```

### Unsupported baseline changed

`task verify` failed at `export --check-unsupported`, which printed
`+ <line>` / `- <line>`. To leave the object unmanaged on purpose:

```sh
task export -- --check-unsupported --update
git commit -am "unsupported: <what changed>"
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

This config repo manages every repository whatever its visibility, so a flip
is an ordinary setting change: set `visibility` in `repos/web.yaml`, then
"Change a setting". The steps below are for an owner with one config repo
per visibility (`repos.visibility: public` and `private`). The flip itself is done outside the engine, then the repository
moves from the source config repo to the target one:

```sh
# owner go
gh repo edit acme-org/web --visibility <public|private> --accept-visibility-change-consequences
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

- **Where.** The `tfstate` branch of this repository
  (`GITHUB_YAML_STATE_REPO` unset means this repository).
  `GITHUB_YAML_STATE_BRANCH` and `GITHUB_YAML_STATE_PATH` override the branch
  and the directory inside it, for the runs whose environment sets them:
  the workflows in `.github/workflows/` set neither, so CI keeps `tfstate`
  and `.` until both workflows set the same values as local runs. A missing branch is started as an orphan
  branch with a README on the first run and pushed with the first state
  write.
- **The clone.** Every command that reads state clones the branch into the
  git-ignored `.state/`. A command that wrote state commits only the state
  files it changed, on success and on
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
   with the key), in 1Password for `op.env`; comment out
   `GITHUB_YAML_STATE_KEY_NEXT` again; and for CI, `gh secret
   set GHYAML_STATE_KEY` with the next value and `gh secret delete
   GHYAML_STATE_KEY_NEXT`. Keep the retired key.
4. `rekey` has already reopened every state file, `forgotten/` included,
   with the new key alone; `task verify` now confirms the stacks plan with
   it.
5. Write the rotation date in this README.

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
state files, `README.md` and `.gitignore` over the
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

The workflows in `.github/workflows/` (`github-as-code.yml`, `adopt.yml`
and `rotate-state-key.yml`) are thin callers that `upgrade` renders and
owns (do not edit them: change `ci:` in `github-yaml.yaml` and run `go tool
github-yaml upgrade`). The jobs run in the engine's reusable workflows,
pinned to the commit of the engine release in `go.mod`, on the runner in
`ci.runner`; the runner needs `bash`, `git`, `gh`, `jq` and `openssl`. The
full reference (the Apps' permissions, the gating table, the adopt flow,
the digest) is
[docs/ci.md](https://github.com/TohaUA/github-yaml/blob/v0.1.0/docs/ci.md).

Two GitHub Apps split read from write: the write App never reaches a run a
pull request starts. The state stays encrypted on this repository's
`tfstate` branch (see "State in git"): the read App's token clones it, the
write App's token pushes it, so both Apps need the repository permission
Contents: read and write on this repository. The read App can therefore
push, but a push by anyone other than an organization owner never applies.
As defense in depth, protect `main` with a ruleset that requires a pull
request, with no bypass.

| Secret | Holds | Where |
|---|---|---|
| `GHYAML_READ_APP_CLIENT_ID`, `GHYAML_READ_APP_KEY` | the read App: preflight, plan, drift, adopt, and rotate's owner checks | repository secret |
| `GHYAML_STATE_KEY` | the state key, `<key-id>:<passphrase>` | repository secret |
| `GHYAML_STATE_KEY_NEXT` | the next state key, only while rotating ("Rotate the state key") | repository secret |
| `GHYAML_BILLING_EMAIL` | the organization's billing email | repository secret |
| `GHYAML_WRITE_APP_CLIENT_ID`, `GHYAML_WRITE_APP_KEY` | the write App: apply, the state push, and rotate's rekey | secret of environment `apply` |

A `*_APP_CLIENT_ID` secret holds the App's client ID (`Iv23…`), shown as
Client ID on the App's settings page, not its numeric App ID; a `*_APP_KEY`
secret holds a private key generated on that page.

- **Preflight**, every run: a pull request must come from this repository,
  the engine version in `go.mod` must match the workflow's, and the read App
  secrets must be set. With a read App token, it then checks that this
  repository is private or internal (read from the API; it fails closed),
  that every user with write access to it (directly, through a team,
  through the base permission or as an outside collaborator) is one of the
  organization owners, and that every run but the drift schedule and a
  Dependabot pull request (a push, a dispatch or a pull request) was
  started, and re-run, by an organization owner (an App or a bot never is).
  Organization owners already hold every power here (secrets, workflow
  edits), so they are the only write principals CI accepts. Installed
  GitHub Apps and deploy keys are not users, so this check does not see
  them: one with write access can still push a branch, and a pull request
  it opens or pushes to fails the preflight, since its plan would run the
  branch's code (`go.mod` can replace the engine) with the read App key.
  Open and update pull requests as an organization owner. One exception:
  the pull request `adopt.yml` opens as `github-actions[bot]` from an
  `adopt/` branch of this repository. Its CI runs only once an
  organization owner selects "Approve workflows to run", and for that pull
  request alone the preflight accepts `github-actions[bot]` as the actor
  and requires the run's triggering actor to be an organization owner.
  Approve it only when its diff touches nothing but `repos/*.yaml` and
  `unsupported.txt`: its plan runs the branch's code with the read App
  key. Dependabot runs get no Actions secrets, so they only
  validate.
- **Plan** (read App): `validate`, then `plan-all --classify` against the
  state branch, with the same log, class and digest as described in
  docs/ci.md. A pull request plans only the stacks its changed files feed
  (`changed --base HEAD^1`); pushes, dispatches and the daily run plan
  every stack.
- **Apply** (`main` only, when the plan has changes, in environment
  `apply`): a safe plan applies on merge. With the default `ci.unsafe:
  hold`, an unsafe plan is never applied on push: the run shows a notice
  with its digest; an organization owner
  reads the plan, then applies exactly that plan:

  ```sh
  gh workflow run github-as-code.yml --ref main -f approve_digest=<hex>   # owner go
  ```

  With `ci.unsafe: auto` in `github-yaml.yaml` (then `go tool github-yaml
  upgrade`, and merge both files), an unsafe plan applies like a safe one:
  `apply-skipped` never runs for an unsafe plan, and a merged destructive
  change applies immediately. It applies the plan current at the push or
  dispatch, including drift the pull request did not show (a collaborator
  or label added on GitHub is removed). Prerequisite: a ruleset on `main`
  that requires a pull request, with no bypass.

  A run's first apply unpacks the plans the plan job saved (sealed with
  the state key, refused unless their digest is the plan job's); a re-run
  of the apply job alone plans again with the read App instead and
  applies only when that plan's digest equals the plan job's. Either way
  it applies only the digest approved, when one is given. It checks again
  that the run was started, and re-run, by organization owners (a re-run of
  the apply job alone skips the preflight), then mints the write App token
  and runs `apply-all` with the write App. It pushes the state in a final
  step that always runs once that check passed, with a write App token of
  its own; see "After exit 75" (`state not pushed`) when that step fails.
- **Drift**: a daily run plans with `--require no-changes` and never
  applies; any change fails it.
- **Adopt**: `adopt.yml`, dispatched from `main` by an organization owner
  with repository names (or `missing`), runs the same owner checks, checks
  again before its first token, exports the repositories with the read App,
  plans them adopt-clean, and plans the organization stack, which must have
  no changes (an adoption that changes a runner group or `archived` there
  is refused: adopt it locally with `task adopt-repo`). It then opens a
  pull request as `github-actions[bot]` with the files and the plan
  summary; approve its CI as above. No write App secret reaches it, but
  the read App has Contents write wherever it is installed, so its tokens
  could push: only an organization owner starts it, from `main`.
- **Rotate**: `rotate-state-key.yml`, dispatched from `main` by an
  organization owner, runs the same owner checks, then rekeys in
  environment `apply` with the write App after checking the owners again
  (see "Rotate the state key").
- **Tokens**: each App installation token lasts 1 hour and is minted right
  before the step that uses it. A plan or an apply that runs longer fails
  with GitHub's 401 from then on; read its log before running it again.
- **Queueing**: runs on the same ref wait for each other, and the apply
  jobs wait for each other; a local apply pushes to the same state branch,
  which takes one push at a time (see "State in git", Locking).

The organization owners set up, once (owner go): the read App (installed on
all repositories; it needs Contents read and write, because GitHub shows
merge settings only to that permission and git clones the state with it)
and the write App (Contents read and write on this repository too, for the
state push); the repository secrets above; and the environment `apply`,
deployable from `main` only, with the two write App secrets (only there:
the plan fails while either is also a repository or organization secret,
which every run, pull requests included, would get). For `adopt.yml`,
Settings, Actions, "Allow GitHub Actions to create and approve pull
requests" (without it, the run prints a compare link instead of opening the
pull request). An organization on
GitHub Free cannot configure environments on a private repository
(<https://docs.github.com/en/actions/how-tos/deploy/configure-and-manage-deployments/manage-environments>).
GitHub refuses secret names that start with `GITHUB_`, so each secret is
mapped onto the variable the engine reads (`GITHUB_TOKEN`, the App's
installation token; `GITHUB_APP_ID`, which takes the client ID, `GITHUB_APP_INSTALLATION_ID`,
`GITHUB_APP_PEM_FILE`, `GITHUB_YAML_STATE_KEY`, `TF_VAR_billing_email`).
