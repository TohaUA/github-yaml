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
| `imports/` | import IDs written by `export`, used to adopt existing resources |

Every YAML file starts with a `# yaml-language-server: $schema=...` line, so
editors complete and check keys.

## Workflow

```sh
task export -- --repo <repo>   # adopt an existing repository
task export -- --org --protected-admins <login>
task validate
task plan -- --repo <repo>     # must print adopt-clean for a first adoption
task apply -- --repo <repo>
task plan-all                  # every stack; apply-all applies the changed ones
task unmanaged                 # repositories without a YAML file
task forget -- --repo <repo> --reason transferred   # a repository that left
```

`plan`, `plan-all`, `forget`, `export` and `unmanaged` read GitHub with your
own `gh auth token` (it needs `read:org`); Terraform itself authenticates
only as the organization's GitHub App from `op.env`.

`export` prints what it cannot express as `unsupported:` lines. Settle each
one in GitHub, or by an engine release that models it, before the first
apply; never edit the YAML to hide a diff.

## Upgrading the engine

The `tool` line in `go.mod` is the only version pin: the CLI, the Terraform
modules, the provider lock and the schemas move together.

- Dependabot opens a `gomod` pull request for each engine release. CI plans
  every stack; when every plan prints `No changes.`, the update is safe.
- By hand:

  ```sh
  go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@vX.Y.Z
  go tool github-yaml upgrade   # YAML migrations, then new $schema headers
  task plan-all                 # every stack must print "No changes."
  ```

Rolling back means pinning the previous version again, which is safe until
something has been applied with the newer one.
