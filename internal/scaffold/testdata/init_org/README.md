# GitHub configuration for acme-org

This repository describes the GitHub organization `acme-org` in YAML. The
[github-yaml](https://github.com/TohaUA/github-yaml) engine turns it into
OpenTofu plans; the repository itself holds no `.tf` files.

| Path | What |
|---|---|
| `github-yaml.yaml` | owner, kind, `state.mode` (s3) and the S3 state backend, and `repos.visibility` (all: the repositories this config repo manages) |
| `op.env` | `op://` references for the credentials, never values |
| `defaults.yaml` | settings every repository inherits |
| `repos/<repo>.yaml` | one file per repository, named with GitHub's exact case |
| `dependabot-policy.yaml` | optional: the Dependabot update blocks and labels that repositories share |
| `dependabot/<repo>.yaml` | optional: one repository's own Dependabot overrides; the name must equal `repos/<repo>.yaml` exactly |
| `org/` | `org.yaml`, `members.yaml`, `teams.yaml`, `runner-groups.yaml`, and optionally `custom-properties.yaml` and `rulesets.yaml` (each authoritative when present) |
| `unsupported.txt` | what `export` found on GitHub but cannot model, one sorted `<stack>: <entry>` line each; `task verify` compares it with GitHub |
| `.plans/` | saved plans, `summary.txt` and the import IDs resolved at plan time (git-ignored) |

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
| `task upgrade -- vX.Y.Z` | `go get -tool …@vX.Y.Z` → `go mod tidy` → `upgrade` → `validate`; then run `task verify` | 0 |
| `task adopt` | `validate` → `export --missing` → `plan-all --require adopt-clean` | 1 |
| `task adopt-repo -- R` | `export --repo R` → `plan --repo R --require adopt-clean` → `plan --org --require no-changes` | 2 |
| `task new-repo -- R` | `new --repo R` → `plan --repo R --require creates-repo` | 1 |
| `task verify` | `unmanaged` → `plan-all --require no-changes` → `export --check-unsupported` | 1 |
| `task adopt-roundtrip` | `export --check` (adoption only, see below) | 0 |
| `task accept -- R` | `export --repo R` → `plan --repo R --require adopt-clean` | 1 |
| `task accept-org` | `export --org` → `plan --org --require adopt-clean` | 1 |

`export`, `unmanaged`, `new` and `label-rename` read GitHub with your own `gh auth token`,
never a `GITHUB_TOKEN` from the environment: the task removes `GITHUB_TOKEN`
for the command and fails when `gh auth token` fails. `plan`, `plan-all`, `refresh`, `forget` and `untaint` also use the `gh` token
for the CLI's own reads (preflight, import resolution, forget's and untaint's checks), so
the token needs `read:org` (and `admin:org_hook` for `export --org`). Exporting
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

The CLI exits 0 on success, 1 when a gate or check fails, 75 when an apply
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
repository then.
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
every YAML file.

Dependabot opens a `gomod` pull request for each engine release; it changes
only `go.mod` and `go.sum`. Check out its branch and run the same
steps with the version it names, so the YAML migrations and the `$schema`
headers move too; push, then merge it.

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
`go.mod`, `go.sum` and the `$schema` headers together. Pinning the previous version in `go.mod` alone is
not a rollback: `upgrade` does not go down (`downgrades are not
supported`). The revert is safe until something has been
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
  GitHub may be partly changed. It is never retried blind. Single stack:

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

- `state locked by another run`: nothing was changed. Clearing a lock is the
  one step in this runbook that needs the owner's judgment beyond reading a
  plan: the owner confirms that no other github-yaml run is active (a
  co-admin's too). If one is, wait for it to end and rerun the same command.
  If none is, the lock is stale, and the owner, and only the owner, runs the
  `tofu force-unlock <ID>` that the message names, from this
  repository's root, in the stack's own OpenTofu data directory (the failed
  run left it initialised on the stack's state key). For repository `web`:

  ```sh
  op run --env-file=op.env -- env TF_DATA_DIR="$PWD/.terraform-data/repos/web" \
    tofu -chdir="${XDG_CACHE_HOME:-$HOME/.cache}/github-yaml/$(go tool github-yaml version)-s3/terraform/root/repo" \
    force-unlock <ID>
  ```

  For the org stack, use `.terraform-data/org` and `terraform/root/org`.

  Then rerun the command that failed. No task runs force-unlock.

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

### CI

This config repo keeps its state in S3 and runs locally: CI workflows for
an organization need `state.mode: git` (the state on this repository's
`tfstate` branch).
