# Handle drift

`task verify`, or the daily CI run, failed because GitHub no longer matches
the YAML. Start with what it printed:

| It printed | Do this |
|---|---|
| changes in a plan | [Undo the change](#undo-a-change-made-on-github) or [keep it](#keep-a-change-made-on-github) |
| `live, not in YAML: …` | [Keep or remove the object](#keep-or-remove-an-object-added-on-github) |
| `+ <line>` or `- <line>` | [Something unsupported changed](#something-unsupported-changed) |
| `token expires <date>; rotate it` | [Rotate the token](rotate-credentials.md) |
| `was recreated on GitHub` | [An object was recreated](recover.md#an-object-was-recreated-on-github) |
| a repository that is not managed | [Adopt it](repositories.md#adopt-one-repository) |

In an organization, run the
[organization check](organization.md#check-the-organization-stack) after each
repository apply. For its members, teams, runner groups and settings, see
[Manage an organization](organization.md#take-a-change-made-on-github-into-the-yaml).

## Undo a change made on GitHub

Put GitHub back to what the YAML says:

```sh
task plan-all
# read the plan
task -x apply-all
task verify
```

This does not remove an object that was added on GitHub: see
[below](#keep-or-remove-an-object-added-on-github).

## Keep a change made on GitHub

Take the change into the YAML:

```sh
task accept -- web
git diff                             # read it
task -x apply -- --repo web
git commit -am "repos/web: accept live state"
task verify
```

`accept` rewrites the whole file. Hand edits are replaced, and keys the file
inherited from `defaults.yaml` are written out, so read the diff before you
commit. Always run the apply: when the change includes a new object, the
apply imports it.

## Keep or remove an object added on GitHub

For example, `task verify` printed `live, not in YAML: rulesets[hotfix]`.

To keep it, follow [Keep a change made on GitHub](#keep-a-change-made-on-github).

To remove it, take it under management first, then delete it:

```sh
task accept -- web
# read the plan
task -x apply -- --repo web
# delete rulesets.hotfix from repos/web.yaml
task plan -- --repo web              # shows exactly one destroy
# read the plan
task -x apply -- --repo web
git commit -am "repos/web: remove ruleset hotfix"
task verify
```

Deleting the object on GitHub yourself works too; then run `task verify`.

## Something unsupported changed

`unsupported.txt` lists what `export` found on GitHub but cannot manage, such
as webhooks. `+ <line>` is new on GitHub, `- <line>` is gone.

To leave it unmanaged on purpose, accept the new list:

```sh
task export -- --check-unsupported --update
git commit -am "unsupported: <what changed>"
task verify
```

With `repos.visibility: public` the list lives in the state repository, so
push it there with `task -x state-push` instead of committing.

To remove it, remove it on GitHub, then run `task verify`.
