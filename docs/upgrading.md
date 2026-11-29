# Upgrades and compatibility

## One pin

The config repo's `go.mod` `tool` line is the only version pin. The CLI,
the HCL modules OpenTofu runs, the provider lock, the OpenTofu version
(`.opentofu-version`) and the schemas travel together in that version.
The committed `go.sum` makes a re-pointed tag fail, and Go's public checksum
database adds a second check: a published version can never change.

## Release promises

| Release | May change | Promise |
|---|---|---|
| patch | fixes | existing YAML stays valid; existing configs plan `No changes.` |
| minor | new optional keys and features | same; a new key defaults to "not managed" or the GitHub default |
| major (minor while `0.x`) | renamed or removed keys, moved resources, changed defaults, provider major | ships YAML migrations, `moved` blocks and upgrade notes |

## Update flow

- Dependabot `gomod` PR. Configure `allow: dependency-type: all`, because
  `go get -tool` records the engine as `// indirect`.

  `changed` maps a `go.mod` or `go.sum` change to every stack. Run
  `task verify`; all `No changes.` means the update is safe.
- Manually, with the scaffolded Taskfile:

  ```sh
  task upgrade -- vX.Y.Z   # go get -tool …@vX.Y.Z, go mod tidy, upgrade, validate
  task verify              # unmanaged, plan-all --require no-changes, export --check-unsupported
  ```

## Breaking changes cost config repos little

The engine owns the OpenTofu roots, so `moved` blocks fix state addresses on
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
the commit diff; patch releases add none. The test skips when `tofu` is
not on `PATH`; CI has it.

## Version checks

The CLI refuses to run if the installed OpenTofu (`tofu version`) is outside
the engine's `required_version`. It never runs `terraform`.

## v0.2.3 to v0.2.4

- `export` fails when a rate limit outlasts the wait cap or the retry
  budget, instead of recording the endpoint as "not readable with this
  token" in `unsupported.txt`. Rerun the export once the limit resets.
- For a user config repo outside `repos.visibility: public`, `unmanaged`
  and a full or `--missing` export check `GET /user` and exit 2 when the
  token belongs to another account (before, they listed that account's
  repositories, found none of the owner's and reported clean). Use the
  owner's own token.
- `new` writes `visibility: public` in a config repo with
  `repos.visibility: public` (before, it wrote `private`, which that
  config repo's `validate` refuses). Other scopes still get `private`.
- An organization's repository export fails when the token cannot read
  the org's runner groups (`/orgs/{o}/actions/runner-groups` or a selected
  group's repositories answers 403/404). Before, it wrote no
  `runner_group` and only reported it, so the next org apply removed the
  repository from its runner group. Export with a token that reads runner
  groups: `admin:org` on a classic PAT or OAuth token (`read:org` is not
  enough; `gh auth refresh -s admin:org` adds it), or the organization
  "Self-hosted runners" read permission on a fine-grained token or GitHub
  App.
- With `repos.visibility: public`, `export --check`, `export
  --check-unsupported`, `export` and `new` no longer print the new name of
  a managed repository that was renamed (or transferred) and is not public
  any more: the error says it `resolves to a repository that is not
  public`. `plan`, `plan-all` and `refresh` already stopped at preflight's
  scope check, which names only the old name.
- An empty repository (no first commit) is skipped by `export` and `export
  --missing`: no `repos/R.yaml`, no unsupported line, and a `skipped R:
  empty repository: push a first commit before adopting` note. `export
  --repo R` (and so `task adopt-repo -- R`) fails with that message (exit
  1) and writes nothing. `unmanaged` lists it as `empty (not adoptable yet): R` (summary
  mode: ` empty=<n>`) and exits 0 when it is the only finding, so `task
  verify` runs all three steps while one exists. A file already committed
  for an empty repository stays managed as before; a full or `--overwrite`
  export skips it and keeps its `unsupported.txt` lines as they were, and
  `export --check`, `--check-unsupported` and `--check-unsupported
  --update` take those same lines, so they report no difference for it.
  `upgrade` does not
  rewrite README.md: in its "Repositories excluded from adoption" section,
  replace the text from "until it has a commit:" through the paragraph
  ending "to check the rest." with:

  ```markdown
  until it has a commit. `export` skips it, writing no file and no
  unsupported line, and prints `skipped R: empty repository: push a first
  commit before adopting`; `task adopt` then plans the other repositories
  only. `task unmanaged` lists it as `empty (not adoptable yet): R` and does
  not fail on it, so `task verify` checks the rest.

  Once `R` has a commit, adopt it with "Adopt a repository created in the UI".
  ```
- GitHub repository names are case-insensitive, and `repos/` file names
  are now compared that way. `new --repo R` exits 1 when a `repos/` file
  name equals `R` ignoring case; `export` and `export --missing` exit 2,
  writing nothing, when a listed repository has such a file under another
  spelling (rename the file to GitHub's spelling); `validate` reports two
  `repos/` files whose names are equal ignoring case (possible on a
  case-sensitive filesystem only).

## v0.2.2 to v0.2.3

v0.2.3 is a patch release: every v0.2.2 file stays valid. It fixes the
scaffolded `github-as-code.yml`: while a config repo manages no stack yet
(right after `init`), the plan job failed with exit 1 and no message,
because `grep -v '^#' .plans/summary.txt` found no line and `pipefail`
failed the digest step. `upgrade` does not rewrite workflows; in
`.github/workflows/github-as-code.yml`, change both lines

```sh
digest=$(grep -v '^#' .plans/summary.txt | sha256sum | cut -c1-64)
got=$(grep -v '^#' .plans/summary.txt | sha256sum | cut -c1-64)
```

to

```sh
digest=$({ grep -v '^#' .plans/summary.txt || true; } | sha256sum | cut -c1-64)
got=$({ grep -v '^#' .plans/summary.txt || true; } | sha256sum | cut -c1-64)
```

Digests of non-empty summaries are unchanged.

## v0.2.1 to v0.2.2

v0.2.2 is a patch release: the engine is now a public Go module, fetched
through the Go module proxy and checked against the public checksum database.
Every v0.2.1 file stays valid, and `init` no longer scaffolds private-module
access. `upgrade` does not rewrite a config repo's workflows, Dependabot file
or README; remove by hand:

- in `.github/workflows/github-as-code.yml` and `rotate-state-key.yml`: the
  `GOPRIVATE`, `GONOPROXY` and `GONOSUMDB` lines of the top-level `env:`
  (and `env:` itself when nothing is left), and every step named
  `Engine read access`;
- in `.github/dependabot.yml`: the commented `registries:` blocks and the
  comment above them;
- the Dependabot secret `ENGINE_READ_TOKEN`, and the engine repository from
  the read PAT's repository selection;
- in `README.md`: every sentence about the engine being private or about
  `ENGINE_READ_TOKEN`: the private-module steps of "Install" and the
  pointer to it in the introduction, the read PAT's "fetch the engine"
  clause and the Contents row's "the engine while it is private" in "PAT
  rotation", the `ENGINE_READ_TOKEN` command there, and the paragraph in
  "CI" on the read PAT reading the engine; compare with a fresh `init`.

On each machine, remove `github.com/TohaUA/github-yaml` from `GOPRIVATE`,
`GONOPROXY` and `GONOSUMDB` (`go env -w`), keeping every other pattern.

## v0.2.0 to v0.2.1

v0.2.1 is a patch release: every v0.2.0 file stays valid. Two combinations
that cannot fully work now warn in `validate`; v0.3.0 will refuse them.

- `repos.visibility: public` with S3 state (set, or by default with no
  `state` key). `validate` prints `warning: repos.visibility public needs
  state.mode git`, and `init --visibility public` needs `--state git`. A
  public config repo keeps `unsupported.txt` in the state repository, so
  `export`, `forget` and `rename` already refuse the combination; `plan` and
  `apply` do not check it.
  - A config repo that never applied: switch to git state as described in
    [Switch a config repo that never applied to git
    state](#switch-a-config-repo-that-never-applied-to-git-state), or drop
    the scope.
  - A config repo that has applied with S3 state: that recipe does not
    cover it. Its state would have to be moved to git state first, which
    the engine does not do. Otherwise set `repos.visibility` to `all` (or
    remove it; `all` is the default) to keep S3 state.
- `community.private_vulnerability_reporting` applies to public
  repositories only, like `fork_pr_approval` and `pull_request_creation`
  (which `validate` already refuses on non-public repositories). `validate`
  warns on a non-null value on a repository whose effective visibility is
  not public, also when the value comes from `defaults.yaml`. On 2026-11-29
  `GET /repos/{owner}/{repo}/private-vulnerability-reporting` answered 404
  Not Found for a private repository; the GitHub docs say only that owners
  and administrators of public repositories can allow it. Remove the key
  from such a repo file, or set it to `null` there to opt out of
  `defaults.yaml`.
- `export` no longer writes `fork` for a non-public fork; it reports the
  fork source in `unsupported.txt` instead, so the exported file passes
  `validate`.
- With `--log summary`, a visibility change prints
  `warning: visibility-change (<n> stack(s))` without the repository.

## v0.1 to v0.2

v0.2 runs OpenTofu (`tofu`) instead of Terraform and adds optional keys;
every v0.1 file stays valid.

- Install OpenTofu at the version in the engine's `.opentofu-version`
  (`required_version` is `>= 1.13`). A machine needs no `terraform`.
- `state.mode` absent means `s3`: a v0.1 config repo keeps its S3 backend
  and its `backend:` block unchanged, and its state stays unencrypted:
  leave `GITHUB_YAML_STATE_KEY` unset. The engine's encryption is enforced
  and configures no `unencrypted` fallback method, so OpenTofu refuses state
  already written in plaintext ("encountered unencrypted payload without
  unencrypted method configured") and every plan fails until the key is
  unset. There is no plaintext-to-encrypted migration; on S3 the key can be
  set only before a stack's first apply.
- New optional keys, absent meaning "not managed" or the GitHub default:
  `state.mode`, `repos.visibility` (default `all`), and in repo files
  `labels`, `community` and `fork`.
- New commands: `state push`, `rekey`, `label-rename`; new flags
  `--classify`, `--log summary` and `--secrets env`. Run `task upgrade -- v0.2.0`;
  the scaffolded Taskfile, `.gitignore`, `op.env` and README of a v0.1 config
  repo are not rewritten. Compare them with a fresh `init` and copy the new
  tasks (`rekey`, `state-push`, `label-rename`) and runbook sections by hand.

### Switch a config repo that never applied to git state

There is nothing to migrate when no apply has run: no state exists yet.

1. In `github-yaml.yaml`, replace the `backend:` block with
   `state: {mode: git}` (and set `repos.visibility` if the owner splits
   repositories over two config repos).
2. In `op.env`, drop the `AWS_*` lines and add
   `GITHUB_YAML_STATE_KEY=op://<vault>/<item>/<field>` (and, for scope
   `public`, `GITHUB_YAML_STATE_REPO=op://<vault>/<item>/<field>` naming a
   separate private repository). The owner creates the key in 1Password:
   `<key-id>:<passphrase>`, passphrase at least 32 characters.
3. Add `.state/` to `.gitignore` (for scope `public`, also `op.env` and
   `unsupported.txt`; move an existing `unsupported.txt` into the state
   repository's root instead of committing it).
4. `task validate`, then `task plan-all`: the first run starts an orphan
   `tfstate` branch in `.state/` (pushed with the first state write) and
   plans as before.

A config repo that has applied with S3 state is not switched this way; its
state would have to be moved first, which the engine does not do.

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
