# Contributing

Issues and pull requests are welcome. For a security problem, follow
[SECURITY.md](SECURITY.md) instead of opening an issue.

## Setup

- Go, at the version in `go.mod`.
- OpenTofu, at the version in `.opentofu-version`. Tests that run `tofu`
  skip without it, so install it to run the whole suite.

## Checks

CI runs these on every pull request; run them before you push:

<!-- BEGIN GEN:checks -->
```sh
go vet ./...
go test ./...
tofu fmt -check -recursive terraform
```
<!-- END GEN -->

CI also runs `tofu test` in every `terraform/modules/*` and
`terraform/root/*` directory (see `.github/workflows/ci.yml` for the
environment it sets), actionlint over the engine's workflows and the rendered
callers:

```sh
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 .github/workflows/*.yml internal/scaffold/testdata/*/.github/workflows/*.yml
```

and the owner-data check (see [No owner-specific data](#no-owner-specific-data)).

Generated docs: change the source, run `go generate ./...`, review the diff.

Agents, and contributors who want the layout, checks and rails on one page,
read [AGENTS.md](AGENTS.md).

## Compatibility

Read [docs/upgrading.md](docs/upgrading.md) before changing keys, defaults or
resources. A patch release keeps existing YAML valid and existing configs at
`No changes.`; renaming or removing a key needs a migration and upgrade notes.
`compat/<v>/expected.json` changes only through
`go test ./internal -run TestCompat -update`, reviewed as data in the diff.

## No owner-specific data

Use the synthetic values the fixtures already use (`acme-org`,
`example-org`, `jdoe`, `example-user`, `example-runner-set`,
`https://s3.example.test`, `op://Vault/item/field`), never real names,
endpoints, logins or secrets. CI scans the tree and the history for them with
`scripts/check-no-owner-data.sh`; the scan does not run on pull requests from
forks or Dependabot, so it runs again after the merge.

## Commits and pull requests

- Commit subjects follow [Conventional Commits](https://www.conventionalcommits.org/):
  `fix(export): …`, `feat: …`, `docs: …`.
- Pull requests are squash-merged and the PR title becomes the commit
  subject, so give the PR a Conventional Commits title.
- Keep one change per pull request, with tests for the behavior it changes.

By contributing, you agree that your contribution is licensed under the
[MIT License](LICENSE).
