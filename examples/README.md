# Examples

Two complete config repositories with made-up owners. Both pass
`github-yaml validate`, and `internal/examples_test.go` keeps them that way.

| Directory | Owner kind | Shows |
|---|---|---|
| [`user/`](user/) | user account (`example-user`), public repositories only (`repos.visibility: public`) | defaults with `community` settings, a minimal repo, a repo with a ruleset, a collaborator, a deploy key and a variable, a fork with its own labels and `community` values, an archived repo |
| [`org/`](org/) | organization (`example-org`) | org settings and Actions policy, members, nested teams, a runner group joined via `defaults.yaml`, team access, environments with branch patterns, a public repo opting out of the runner group, custom property definitions with values set in `defaults.yaml` and a repo file, an org ruleset selecting repositories by custom property |

## Files

| File | Purpose |
|---|---|
| `github-yaml.yaml` | owner, kind, `state.mode` (both use `git`: encrypted state on a git branch) and, for `user/`, `repos.visibility` |
| `op.env` | `op://` references only, never values; each line is commented until filled in. Committed here as placeholders; a real public config repo git-ignores it |
| `defaults.yaml` | keys every `repos/<repo>.yaml` inherits (archived repos ignore it) |
| `repos/<repo>.yaml` | one file per repository; the file name is the repository name |
| `org/org.yaml` | org settings, Actions policy, `protected_admins` and `oidc` (custom property claims and the subject template, each opt-in) (orgs only) |
| `org/members.yaml` | `login: admin \| member`; authoritative |
| `org/teams.yaml` | teams and their direct members; authoritative |
| `org/runner-groups.yaml` | self-hosted runner groups |
| `org/custom-properties.yaml` | custom property definitions; authoritative when present. Repos set values under `custom_properties` |
| `org/rulesets.yaml` | organization rulesets (`branch` and `tag`), selecting repositories by custom property or name; authoritative when present |

A real config repository also has `go.mod`, `go.sum`, `Taskfile.yml`,
`.gitignore`, `.github/dependabot.yml`, a runbook `README.md` and, for a
user in git state mode, the CI workflows in `.github/workflows/`. `init`
writes all of them:

```sh
go run github.com/TohaUA/github-yaml/cmd/github-yaml@<version> init \
  --owner <owner> --kind user|org [--visibility public|private|all]
```

`--state s3 --bucket <bucket> --endpoint <https://s3...> --region <region>
--key-prefix github/<owner>` keeps the state in S3 instead.

## Starting from existing GitHub state

You rarely write these files by hand. For an owner whose repositories
already exist, `task adopt` exports every repository that has no file yet,
and for an org `task export -- --org --protected-admins <login>` writes
`org/`. Every plan then imports what exists; import IDs are looked up on
GitHub at plan time, so no import file is ever written. The runbook's
"First adoption" section has the exact sequence.

Hand-written files are safe too: a `repos/<repo>.yaml` for a repository that
exists on GitHub is imported, not created, and the plan shows only the real
differences. `org/org.yaml` here lists every organization setting because a
setting left out shows as a planned change on adoption.

The deploy key in `user/repos/website.yaml` is a placeholder, not a usable
key.
