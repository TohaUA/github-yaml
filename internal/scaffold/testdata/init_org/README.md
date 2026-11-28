# GitHub configuration for acme-org

This repository describes the GitHub organization `acme-org` in YAML. The
[github-yaml](https://github.com/TohaUA/github-yaml) engine turns it into
Terraform plans; the repository itself holds no `.tf` files.

| Path | What |
|---|---|
| `github-yaml.yaml` | owner, kind and the S3 state backend |
| `op.env` | `op://` references for the credentials, never values |
| `defaults.yaml` | settings every repository inherits |
| `repos/<repo>.yaml` | one file per repository, named with GitHub's exact case |
| `org/` | `org.yaml`, `members.yaml`, `teams.yaml`, `runner-groups.yaml` |
| `unsupported.txt` | what `export` found on GitHub but cannot model, one sorted `<stack>: <entry>` line each; `task verify` compares it with GitHub |
| `.plans/` | saved plans, `summary.txt` and the import IDs resolved at plan time (git-ignored) |

Every YAML file starts with a `# yaml-language-server: $schema=...` line, so
editors complete and check keys. Import IDs are never written by hand: every
plan resolves them from GitHub into `.plans/imports/`.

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
| `task forget -- --repo R --reason transferred\|other` | `forget` | 1 |
| `task export -- …` | `export` | 0 |
| `task unmanaged` | `unmanaged` | 0 |
| `task refresh -- --repo R` / `-- --org` | `refresh` (a refresh-only plan) | 1 |
| `task rename -- --from A --to B` | `rename` | 1 |
| `task upgrade -- vX.Y.Z` | `go get -tool …@vX.Y.Z` → `go mod tidy` → `upgrade` → `validate`; then run `task verify` | 0 |
| `task adopt` | `validate` → `export --missing` → `plan-all --require adopt-clean` | 1 |
| `task adopt-repo -- R` | `export --repo R` → `plan --repo R --require adopt-clean` → `plan --org --require no-changes` | 2 |
| `task new-repo -- R` | `new --repo R` → `plan --repo R --require creates-repo` | 1 |
| `task verify` | `unmanaged` → `plan-all --require no-changes` → `export --check-unsupported` | 1 |
| `task adopt-roundtrip` | `export --check` (adoption only, see below) | 0 |
| `task accept -- R` | `export --repo R` → `plan --repo R --require adopt-clean` | 1 |
| `task accept-org` | `export --org` → `plan --org --require adopt-clean` | 1 |

`export`, `unmanaged` and `new` read GitHub with your own `gh auth token`
(never a `GITHUB_TOKEN` from the environment). So do `plan`, `plan-all`, `refresh` and `forget`
for the CLI's own reads (preflight, import resolution, forget's checks), so
the token needs `read:org` (and `admin:org_hook` for `export --org`); Terraform itself authenticates only as the
organization's GitHub App from `op.env`. Each prompting task plays a sound before
its 1Password prompt; be at the machine to approve it.

### Exit codes

The CLI exits 0 on success, 1 when a gate or check fails, 75 when an apply
stopped mid-way or the state is locked, and 2 on any other error. Plain
`task` reports every failing command as exit 201; `task -x` passes the
command's own code through.

### Gates

- `--require adopt-clean`: the plan only imports, or changes nothing; no
  creates, updates or deletes, and no live object missing from the YAML.
- `--require no-changes`: the plan changes no resource (output-only changes
  pass), no live object is missing from the YAML, and the token the CLI
  checks does not expire within 14 days (`token expires <YYYY-MM-DD>; rotate it`).
- `--require creates-repo`: the plan creates the repository.

A stack that fails its gate has its saved plan deleted, so `apply` and
`apply-all` cannot apply anything from that run. Never edit YAML to make a
gate pass, and never rerun a step to see whether it passes: follow the
matching runbook entry below.

## Runbook

"Owner go" means the owner reads the plan printed by the step before and
decides; nothing is applied without it. Commit a file written by `export`,
`new` or `accept` only after its apply has exited 0.

### Add a repository

```sh
task new-repo -- web                 # refuses if web exists on GitHub
# owner go
task apply -- --repo web
git add repos/web.yaml && git commit -m "repos: add web"
task verify
```

### Change a setting

```sh
# edit repos/web.yaml
task plan -- --repo web
# owner go
task apply -- --repo web
git commit -am "repos/web: <what changed>"
task verify
```

### Archive a repository

```sh
# set `archived: true` in repos/web.yaml
task plan -- --repo web
# owner go
task apply -- --repo web
git commit -am "repos/web: archive"
task verify
```

### Rename a repository

```sh
task rename -- --from web --to site  # moves repos/web.yaml and its unsupported.txt lines
task plan -- --repo site
# owner go
task apply -- --repo site
git commit -m "repos: rename web to site"
task verify
```

`rename` also moves the repository's `unsupported.txt` lines, so `verify`
sees no stale baseline.

### Retire a repository

```sh
task forget -- --repo web --reason transferred   # or --reason other
git add -A repos forgotten unsupported.txt && git commit -m "repos: forget web"
task verify
```

`forget` also removes the repository's `unsupported.txt` lines.

### Upgrade the engine

The `tool` line in `go.mod` is the only version pin: the CLI, the Terraform
modules, the provider lock and the schemas move together. Dependabot opens a
`gomod` pull request for each engine release; by hand:

```sh
task upgrade -- v0.2.0               # go get, go mod tidy, YAML migrations, validate
task verify
git commit -am "engine: v0.2.0"
```

Rolling back means pinning the previous version again, which is safe until
something has been applied with the newer one.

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

### Drift: revert

GitHub was changed by hand; put it back to the YAML.

```sh
task plan-all
# owner go
task -x apply-all
task verify
```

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

After `task accept -- web`, also run `task plan -- --org --require no-changes`:
it fails when the accepted file changed `archived` or `runner_group`, which
the org stack reads. On that failure:

```sh
task plan -- --org
# owner go
task -x apply -- --org
```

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
# owner go
task -x apply -- --repo web
git commit -am "repos/web: keep ruleset hotfix"
```

To remove it, delete the key from `repos/web.yaml`, then:

```sh
task plan -- --repo web              # shows exactly one destroy
# owner go
task -x apply -- --repo web
git commit -am "repos/web: remove ruleset hotfix"
task verify
```

A member, team or runner group: keep it with

```sh
task accept-org
# owner go
task -x apply -- --org
git commit -am "org: keep <login>"
```

or remove it through "Remove a member, team or runner group".

### Remove a member, team or runner group

```sh
# delete the login from org/members.yaml (or the team, or the runner group)
task plan -- --org                   # shows the delete
# owner go
task apply -- --org
git commit -am "org: remove <login>"
task verify
```

### After exit 75

Exit 75 is seen with `task -x`; plain `task` reports 201. The stderr line
tells the two cases apart.

- `stopped mid-way`: an apply was interrupted after GitHub writes began, so
  GitHub may be partly changed. It is never retried blind. Single stack:

  ```sh
  task plan -- --repo web
  # owner go
  task -x apply -- --repo web
  ```

  After `apply-all`:

  ```sh
  task plan-all
  # owner go
  task -x apply-all
  ```

- `state locked by another run`: nothing was changed. The owner confirms
  that no other github-yaml run is active (a co-admin's too), waits for it to
  end if one is, and reruns the same command. If no run is active, the lock
  is stale: the owner, and only the owner, runs the
  `terraform force-unlock <ID>` that the message names, then reruns the
  command. No task runs force-unlock.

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
an edit, `new-repo`, archive, slimming into `defaults.yaml` or an ordinary
upgrade. The one exception is a patch upgrade made during the adoption
window by the engine's Procedure P, after its header-only diff gate passed:
it changes only `$schema` headers, which the export output carries too. The
day-2 gate is `task verify`.
