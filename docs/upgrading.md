# Upgrades and compatibility

## One pin

The config repo's `go.mod` `tool` line is the only version pin. The CLI,
Terraform modules, provider lock and schemas travel together in that version.
`go.sum` and Go's checksum database make a re-pointed tag fail.

## Release promises

| Release | May change | Promise |
|---|---|---|
| patch | fixes | existing YAML stays valid; existing configs plan `No changes.` |
| minor | new optional keys and features | same; a new key defaults to "not managed" or the GitHub default |
| major (minor while `0.x`) | renamed or removed keys, moved resources, changed defaults, provider major | ships YAML migrations, `moved` blocks and upgrade notes |

## Update flow

- Dependabot `gomod` PR. Configure `allow: dependency-type: all`, because
  `go get -tool` records the engine as `// indirect`. The `go.mod` change plans
  every stack; all `No changes.` means the update is safe.
- Manually:

  ```sh
  go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@vX.Y.Z
  go tool github-yaml upgrade
  # then plan every stack and check each prints "No changes."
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

A difference names the resource address. The committed fixture is never
written by the test. Each minor release adds its own `compat/<v>/`, generated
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
