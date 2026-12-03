# Good commands

Prose is not checked: github-yaml plna.

```sh
go tool github-yaml plan --repo web --require adopt-clean
github-yaml validate --dir .   # github-yaml plna in a comment is not checked
$ github-yaml help plan
github-yaml help state
github-yaml help
github-yaml version
github-yaml plan -h
go tool github-yaml plan --repo <repo> --retry-budget <duration> ...
go tool github-yaml state push --dir .
go run github.com/TohaUA/github-yaml/cmd/github-yaml@latest init \
  --owner <login> --kind user|org [--visibility public|private|all]
go tool github-yaml <command>
echo "$(go tool github-yaml version)" && env -u GH_TOKEN go tool github-yaml plan-all --require no-changes
GITHUB_YAML_SOUND=1 task -x apply -- --repo web
task validate
task upgrade -- vX.Y.Z
task adopt-repo -- R
task export -- --org --protected-admins <login>[,<login>]
op run --env-file=op.env -- task plan -- --repo web 2>&1 | tee plan.log
```

```text
github-yaml plna
task plna
```
