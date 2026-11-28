# github-yaml

A CLI that manages GitHub repositories and organisations from YAML files.
It embeds its own Terraform modules and JSON Schemas, so the CLI, the
Terraform code, the provider lock and the schemas are versioned together.

Your configuration lives in a separate repository of YAML files (your config
repo). That repo contains no Terraform; this engine owns all of it.

## Use

Pin the engine as a Go tool in your config repo, then run it from the repo
root:

```sh
go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@<version>
go tool github-yaml <command>
```

## Commands

| Command | Does |
|---|---|
| `validate` | schema-check every YAML file, plus the YAML restrictions |
| `plan --repo R` / `plan --org` | validate, preflight, then init and plan one stack |
| `apply --repo R` / `apply --org` | apply the saved plan file; refuses without one |
| `plan-all` / `apply-all` | every repo then the org |
| `changed --base REF` | JSON list of stacks a git diff touches |
| `unmanaged` | repos on GitHub without a YAML file |
| `export` | live GitHub to YAML plus imports |
| `rename --from A --to B` | move a repo's state and YAML to a new name |
| `forget --repo R` | retire a repo that left this owner |
| `init` | scaffold a new config repo |
| `upgrade` | run YAML migrations to the running engine version |
| `version` | engine version from Go build info |

Only `version` exists in this skeleton; the rest land in later releases.

## Releases

See [docs/upgrading.md](docs/upgrading.md) for what each release type may
change and how to update.

## No owner-specific data here

This repository is public. It holds no owner names, endpoints, logins or
secrets. Test fixtures use synthetic values only (`acme-org`, `jdoe`,
`https://s3.example.test`, `op://Vault/item/field`).
`scripts/check-no-owner-data.sh` enforces this in CI.

## License

MIT
