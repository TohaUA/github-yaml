# Manage repositories

Add, change, rename, archive and retire repositories, and take existing ones
under management.

Run every command in your config repository. In the examples the repository is
called `web`.

- **Read the plan before you apply it.** The steps mark that point with
  `# read the plan`.
- **Commit after the apply has succeeded**, not before.
- `task -x` passes on the CLI's own [exit code](../reference/exit-codes.md).
  Plain `task` reports every failure as 201.
- **In an organization**, run the [organization check](organization.md#check-the-organization-stack)
  after each apply that adds, changes, archives or retires a repository.

With CI set up, you can instead commit the YAML on a branch and open a pull
request: it shows the plan, and merging it applies it
([Gating](../ci.md#gating)).

## Adopt all your repositories

Once, after `init`, with the `op://` references filled in in `op.env` and the
config repository pushed to GitHub:

```sh
task validate
task adopt                           # writes every missing repos/<repo>.yaml, then plans imports only
# read the plan, and settle every `unsupported:` line it printed
task -x apply-all
task adopt-roundtrip                 # must exit 0 before any edit
git add -A && git commit -m "adopt"
task verify
```

For an organization, write its own files first:

```sh
task export -- --org --protected-admins <login>[,<login>]   # admins that may never be removed
```

`task adopt-roundtrip` proves that exporting again gives the same YAML. It is
valid only until the first edit; from then on use `task verify`.

### Empty repositories

A repository with no commit cannot be adopted. `export` skips it and prints
`skipped R: empty repository: push a first commit before adopting`, and
`task unmanaged` lists it as `empty (not adoptable yet): R` without failing.
Once it has a commit, [adopt it](#adopt-one-repository).

## Adopt one repository

For a repository created on GitHub after the first adoption:

```sh
task adopt-repo -- web               # refuses if repos/web.yaml exists
# read the plan: it should only import
task -x apply -- --repo web
git add repos/web.yaml unsupported.txt && git commit -m "repos: adopt web"
task verify
```

With `repos.visibility: public`, leave `unsupported.txt` out of the
`git add`: it lives in the state repository.

If the plan fails, `repos/web.yaml` is already written, so `adopt-repo`
cannot run again. Fix the cause, then continue with
`task plan -- --repo web --require adopt-clean`.

In an organization `adopt-repo` ends with the organization check. If only
that check fails, apply both stacks:

```sh
task -x apply -- --repo web
task plan -- --org
# read the plan
task -x apply -- --org
git add repos/web.yaml unsupported.txt && git commit -m "repos: adopt web"
task verify
```

## Create a repository

```sh
task new-repo -- web                 # refuses if web exists on GitHub
# read the plan
task -x apply -- --repo web
git add repos/web.yaml && git commit -m "repos: add web"
task verify
```

If the plan fails, `repos/web.yaml` is already written, so `new-repo` cannot
run again. Fix the cause, then continue with
`task plan -- --repo web --require creates-repo`.

If your token is limited to selected repositories, the apply creates the
repository and then fails, because GitHub does not add it to the token's
selection. See
[A create that failed part-way](recover.md#a-create-that-failed-part-way).

## Change a setting

Edit `repos/web.yaml`, or `defaults.yaml` for every repository. The keys are
in the [reference](../reference/config/repo.md).

```sh
task plan -- --repo web              # after a change to defaults.yaml: task plan-all
# read the plan
task -x apply -- --repo web          # after plan-all: task -x apply-all
git commit -am "repos/web: <what changed>"
task verify
```

To rename an issue label and keep it on its issues, use
`task label-rename -- --repo web --from A --to B`. Renaming the key in the
YAML would delete the label and create a new one.

## Archive a repository

This is how a repository is retired: github-yaml
[never deletes one](../explanation/how-it-works.md#repositories-are-archived-never-deleted).

```sh
# set `archived: true` in repos/web.yaml
task plan -- --repo web
# read the plan
task -x apply -- --repo web
git commit -am "repos/web: archive"
task verify
```

Keep the file. Deleting `repos/web.yaml` does not retire the repository:
nothing manages it then, and in state mode git the next plan fails until the
file is back.

Archive it here, not on GitHub. If it was archived on GitHub first, see
[A repository was archived on GitHub](recover.md#a-repository-was-archived-on-github).

## Rename a repository

Rename it on GitHub first (Settings, Repository name), then here:

```sh
task rename -- --from web --to site  # moves the state, the YAML files and the unsupported.txt lines
task plan -- --repo site
# read the plan
task -x apply -- --repo site
git commit -m "repos: rename web to site"
task verify
```

`rename` refuses, changing nothing, until GitHub answers to the new name.
What it moves, and what the first plan afterwards replaces, is in
[State moves](../reference/state.md#state-moves).

To undo it before you commit, rename the repository back on GitHub, then:

```sh
task rename -- --from site --to web
git rm -f renamed/web.yaml renamed/site.yaml
```

## Stop managing a repository that left

For a repository you transferred or deleted on GitHub:

```sh
task forget -- --repo web --reason transferred   # or --reason other; --new-location owner/repo is optional
git add -A repos forgotten && { test ! -e unsupported.txt || git add unsupported.txt; } && { test ! -e dependabot || git add -A dependabot; }
git commit -m "repos: forget web"
task verify
```

`forget` refuses while the repository still exists under this owner. It also
removes the repository's `unsupported.txt` lines and its
`dependabot/web.yaml`.
