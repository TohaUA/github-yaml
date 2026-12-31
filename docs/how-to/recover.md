# Recover from a failed run

Never re-run a failed apply just to see whether it passes. Find the line it
printed on stderr first:

| It printed | Go to |
|---|---|
| `stopped mid-way` | [An apply stopped mid-way](#an-apply-stopped-mid-way) |
| `state not pushed` | [The state was not pushed](#the-state-was-not-pushed) |
| `state locked by another run` | [The state is locked](#the-state-is-locked) |
| `was recreated on GitHub` | [An object was recreated on GitHub](#an-object-was-recreated-on-github) |
| a plan that would replace a tainted repository | [A create that failed part-way](#a-create-that-failed-part-way) |
| `is archived on GitHub, but the state still holds` | [A repository was archived on GitHub](#a-repository-was-archived-on-github) |

An interrupted apply and a locked state exit with code 75. Plain `task` hides
the code (it reports 201); `task -x` shows it. If a run printed both `stopped mid-way` and `state not pushed`,
push the state first.

## An apply stopped mid-way

GitHub may be partly changed. Plan again, read what is left, and apply it.

One repository:

```sh
task plan -- --repo web
# read the plan
task -x apply -- --repo web
task verify
```

After `apply-all`:

```sh
task plan-all
# read the plan
task -x apply-all
task verify
```

## The state was not pushed

GitHub was changed, but the new state did not reach the state branch.

### On your machine

The state is committed in `.state/`. Do not delete or edit that directory,
and do not plan or apply first: a fresh clone would read the old state.

```sh
task -x state-push
task verify
```

If the push is refused with `state moved`, another run pushed the same state
file in between. Compare what both runs did before you go on.

### In CI, private repository

The job saved the encrypted state files as the artifact `encrypted-state`,
which is kept for 7 days. Re-running the job does not help, because a new
runner has no `.state/`. Push the files yourself, outside the config
repository; `<state-repo>` is the repository that holds the state, by
default the config repository:

```sh
tmp=$(mktemp -d)
gh run download <run-id> -n encrypted-state -D "$tmp/files"
git clone --quiet --branch tfstate https://github.com/<state-repo>.git "$tmp/state"
cp -R "$tmp/files/." "$tmp/state/"
git -C "$tmp/state" add -A -- '*.tfstate'
git -C "$tmp/state" commit -m "state: push after a failed CI push"
git -C "$tmp/state" push
rm -rf "$tmp"
task verify
```

### In CI, public scope or repository

Artifacts of a public repository are public, so nothing was saved: the new
state is lost, and the state branch holds the one from before the run. Plan
against it from a local clone and read the plan as for a first adoption:

```sh
task plan-all                        # what the run created is imported, or shows as a create
# read the plan
task -x apply-all
task verify
```

Creating an object that GitHub already has fails. Adopt it instead: see
[Adopt one repository](repositories.md#adopt-one-repository) or
[An object was recreated on GitHub](#an-object-was-recreated-on-github).

## The state is locked

Nothing was changed.

**State in git:** another github-yaml run on this machine holds the lock.
Wait for it to end and run the same command again. Never remove the lock by
hand; it goes away with the process.

**State in S3** (with `backend.lock: true`): check that no other run is
active, a co-admin's included. If one is, wait. If none is, the lock is
stale. Release it with the ID from the message, from the root of the config
repository. For the repository `web`:

```sh
op run --env-file=op.env -- env TF_DATA_DIR="$PWD/.terraform-data/repos/web" \
  tofu -chdir="${XDG_CACHE_HOME:-$HOME/.cache}/github-yaml/$(go tool github-yaml version)-s3/terraform/root/repo" \
  force-unlock <ID>
```

For the organization stack, use `.terraform-data/org` and
`terraform/root/org` instead.

Then run the failed command again.

## An object was recreated on GitHub

Someone deleted a ruleset or deploy key on GitHub and created it again, so
the state holds the old ID. A recreated classic branch protection prints no
such message: its plan shows a create of
`module.repository.github_branch_protection.this[<pattern>]`. The fix is the
same:

```sh
task refresh -- --repo web           # drops the old object from the state
# read the plan
task -x apply -- --repo web
task plan -- --repo web --require adopt-clean
# read the plan: it imports the live object
task -x apply -- --repo web
task verify
```

For an organization ruleset, use `--org` instead of `--repo web`. Never
remove the object from the state by hand.

## A create that failed part-way

GitHub created the repository, but the rest of the apply failed. This is what
happens when a token is limited to selected repositories. The state marks the
repository as tainted, and the next plan refuses to replace it.

1. Add the repository to the selection of every token that reads or writes
   it: the one in `op.env`, and in CI `GHYAML_READ_TOKEN` and
   `GHYAML_WRITE_TOKEN`.
2. Clear the mark, then plan again:

   ```sh
   task untaint -- --repo web
   task plan -- --repo web
   # read the plan
   task -x apply -- --repo web
   git add repos/web.yaml && git commit -m "repos: add web"
   task verify
   ```

If GitHub does not have the repository after all, drop it from the state:

```sh
task forget -- --repo web --reason other --tainted-no-id
git add -A repos forgotten && git commit -m "repos: forget web"
```

The details are under
[Plan classification](../reference/planning.md#plan-classification-adopt-clean).

## A repository was archived on GitHub

It was archived on GitHub instead of in the YAML, and can no longer be
planned.

1. Unarchive it on GitHub.
2. [Archive it in the YAML](repositories.md#archive-a-repository).
