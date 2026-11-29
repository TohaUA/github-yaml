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

v0.2.4 is a patch release: every v0.2.3 file stays valid.

- A state key whose passphrase holds `${` or `%{` is now refused with
  `state key: the passphrase holds …` before any OpenTofu call. Such a
  passphrase already failed every run (`Invalid reference`) or, written as
  `$${`, silently encrypted with a different passphrase than the stored one.
  v0.2.4 refuses such a key as current or next, so rotate to a passphrase
  without them (`openssl rand -base64 33` never makes one) with v0.2.3
  before upgrading.
- The scaffolded `rotate-state-key.yml` purge step force-pushed without a
  lease, so a state commit pushed between the rekey and the purge was
  lost. `upgrade` does not rewrite workflows; in
  `.github/workflows/rotate-state-key.yml`, step `FORCE PUSH tfstate`,
  add after `b=$(git symbolic-ref --short HEAD)`

  ```sh
  tip=$(git rev-parse HEAD)
  ```

  and replace

  ```sh
  git -c credential.helper= push --quiet --force origin "HEAD:refs/heads/$b"
  ```

  with

  ```sh
  if ! git -c credential.helper= push --quiet --force-with-lease="refs/heads/$b:$tip" origin "HEAD:refs/heads/$b"; then
    echo "::error::the state branch moved after the rekey (or the push failed); nothing was purged. Run the rotation with purge_history again"
    exit 1
  fi
  ```

  In README.md, "After a suspected key leak" may say the purge is leased
  and fails, purging nothing, when another run pushed state since.
- Git children no longer inherit `GITHUB_YAML_STATE_KEY`,
  `GITHUB_YAML_STATE_KEY_NEXT` or `TF_ENCRYPTION`, and state-store git
  calls run with `-c core.hooksPath=/dev/null -c commit.gpgsign=false`:
  your global hooks no longer run on state commits (and could no longer
  see the key), and a global `commit.gpgsign = true` no longer signs, or
  breaks, them. Nothing to edit.
- `rekey` lists the state files again after its push and fails (exit 1,
  `… were not rekeyed; do not swap the keys yet, run rekey again`) when
  another run added a state file during the rekey. Before, it printed
  `failed=0` and that file still needed the old key after the swap.
- `rename` and `forget` pipe state into `tofu state push -` instead of
  writing a plaintext `copy.tfstate` / `empty.tfstate` to `$TMPDIR`, so an
  interrupted run (Ctrl-C, SIGTERM) no longer leaves plaintext state
  behind. Nothing to edit; delete any `github-yaml-state-*` directory an
  earlier interrupted run left in `$TMPDIR`.
- `rekey` and the scaffolded README's "Rotate the state key" now say what to
  do when `failed` is not 0: the files that did rekey are already pushed, so
  do not swap the keys; fix the cause and run the rekey again until
  `failed=0` (it reads with the next key first, then the current one). The
  rotation workflow already stops there: the purge step never runs after a
  failed Rekey step. `upgrade` does not rewrite README.md; in "Rotate the
  state key", after step 2, add:

  ```markdown
     If `failed` is not 0, or it fails for another reason, do not swap the
     keys (step 3): the files that did rekey are already pushed, the others
     still need the current key. Fix the cause and run the rekey again until
     it prints `failed=0`; it reads each file with the next key first and
     falls back to the current one, so the rekeyed files open too.
  ```
- The scaffolded README's post-purge check used `@{u}..`, which fails
  (`no upstream configured`) in a `.state/` clone the engine bootstrapped.
  In README.md, "After a suspected key leak", replace

  ```sh
  git -C .state status --short; git -C .state log --oneline @{u}..   # both empty: nothing unpushed
  ```

  with

  ```sh
  git -C .state status --short
  git -C .state log --oneline "refs/remotes/origin/$(git -C .state symbolic-ref --short HEAD).."   # both empty: nothing unpushed
  ```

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
