# Manage an organization

Change the organization's settings, members, teams and runner groups. These
are the `org/` files, and they form one stack of their own.

The rules at the top of [Manage repositories](repositories.md) hold here too:
read each plan before you apply it, and commit after the apply.

## Check the organization stack

The organization stack reads `runner_group` and `archived` from every
`repos/<repo>.yaml`, and `runner_group` from `defaults.yaml`. So after a
repository change, check that it needs no change of its own:

```sh
task plan -- --org --require no-changes
```

If that fails on resource changes, apply them:

```sh
task plan -- --org
# read the plan
task -x apply -- --org
```

## Add a member, team or runner group

```sh
# add the login to org/members.yaml (or the team, or the runner group)
task plan -- --org                   # warns when a login adds a paid seat
# read the plan
task -x apply -- --org
git commit -am "org: add <login>"
task verify
```

## Remove a member, team or runner group

```sh
# delete the login from org/members.yaml (or the team, or the runner group)
task plan -- --org                   # shows the delete
# read the plan
task -x apply -- --org
git commit -am "org: remove <login>"
task verify
```

## Take a change made on GitHub into the YAML

A setting, member, team or runner group was changed or added on GitHub, and
you want to keep it:

```sh
task accept-org
git diff                             # read it
task -x apply -- --org
git commit -am "org: accept live state"
task verify
```

To remove something that was added on GitHub, accept it first as above, then
[remove it](#remove-a-member-team-or-runner-group). The
organization's plan fails while GitHub has a member, team or runner group that
the YAML does not list.

## Manage more of the organization

Custom properties, organization rulesets and Actions OIDC claims are each
opt-in: see [Organization features](../reference/organization-features.md).
