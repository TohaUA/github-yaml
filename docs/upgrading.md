# Upgrades and compatibility

## One pin

The config repo's `go.mod` `tool` line is the only version pin. The CLI,
Terraform modules, provider lock and schemas travel together in that version.
The committed `go.sum` makes a re-pointed tag fail. Go's checksum database
adds a second check only for modules outside `GONOSUMDB`. While the engine is
private it is in `GONOSUMDB` (set directly, or through `GOPRIVATE` while
`GONOSUMDB` is unset; see [Install while the engine is
private](../README.md#install-while-the-engine-is-private)), so `go.sum` is the only check.

## Release promises

| Release | May change | Promise |
|---|---|---|
| patch | fixes | existing YAML stays valid; existing configs plan `No changes.` |
| minor | new optional keys and features | same; a new key defaults to "not managed" or the GitHub default |
| major (minor while `0.x`) | renamed or removed keys, moved resources, changed defaults, provider major | ships YAML migrations, `moved` blocks and upgrade notes |

## Update flow

- Dependabot `gomod` PR. Configure `allow: dependency-type: all`, because
  `go get -tool` records the engine as `// indirect`. While the engine is
  private, Dependabot also needs a `git` registry. Add a token that can read
  the engine as a Dependabot secret, define the registry at the top level and
  list it in the `gomod` update ([GitHub: private registries for
  Dependabot](https://docs.github.com/en/code-security/dependabot/working-with-dependabot/configuring-access-to-private-registries-for-dependabot)):

  ```yaml
  registries:
    github-engine:
      type: git
      url: https://github.com
      username: x-access-token
      password: ${{secrets.<SECRET_NAME>}}
  updates:
    - package-ecosystem: gomod
      directory: /
      registries:
        - github-engine
      # schedule, allow: as scaffolded
  ```

  `changed` maps a `go.mod` or `go.sum` change to every stack. Run
  `task verify`; all `No changes.` means the update is safe.
- Manually, with the scaffolded Taskfile:

  ```sh
  task upgrade -- vX.Y.Z   # go get -tool …@vX.Y.Z, go mod tidy, upgrade, validate
  task verify              # unmanaged, plan-all --require no-changes, export --check-unsupported
  ```

## Breaking changes cost config repos little

The engine owns the Terraform roots, so `moved` blocks fix state addresses on
the next apply. `github-yaml upgrade` runs registered YAML migrations (an old
key is accepted with a warning for one release, then removed) and rewrites
`$schema` headers.

## Proof before release

The engine keeps one synthetic config repo per minor release under
`compat/<v>/` (fake owner `example-org`, kind org, no `imports/`), with the
planned resource values in `compat/<v>/expected.json`. `TestCompat`
(`internal/compat_test.go`) runs for every fixture:

1. validate it against the latest release (the highest migration target or
   fixture version);
2. `migrate` it from `<v>` to that release, and validate it again;
3. plan every stack (each repo, then the org) with the shipped roots, a mock
   provider and an empty import map, and compare each planned resource's
   values with `expected.json`.

A difference names the resource address. The test never writes the committed
fixture, except `expected.json` under `-update`. Each minor release adds its own `compat/<v>/`, generated
once with `go test ./internal -run TestCompat -update` and reviewed as data in
the commit diff; patch releases add none. The test skips when `terraform` is
not on `PATH`; CI has it.

## Version checks

The CLI refuses to run if the installed Terraform is outside the engine's
`required_version`.

## Rollback

Re-pin `go.mod`. This is safe until something is applied; a newer provider may
upgrade the state format, and upgrade notes flag such releases.

## Developing the engine against a real config

Use an untracked `go.work`, or an uncommitted
`replace github.com/TohaUA/github-yaml => ../github-yaml` in the config repo.
Nothing private enters the engine.

## Missing capability

Add it to the engine as a generic option. Config repos never get their own
`.tf` files.
