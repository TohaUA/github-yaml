# The config repository

What `init` and `upgrade` write into it, and how commands get its
credentials.

## `init`

`init --owner O --kind user|org [--state git|s3] [--visibility public|private|all]
[--bucket B --endpoint URL --region R --key-prefix P] [--module M]
[--engine-version vX.Y.Z] [--runner R] [--dir D]` creates a config repository. `--state`
defaults to `git` and `--visibility` to `all`; the four S3 flags are required
with `--state s3` and refused otherwise, and `--visibility public` needs
`--state git`. `--runner` (default `ubuntu-latest`) is written to `ci.runner`
and into the CI callers; it is only for `--kind user` with `--state git`,
never `ubuntu-slim`, and with `--visibility public` it must be
`ubuntu-latest`, `ubuntu-NN.NN` or `ubuntu-NN.NN-arm`. It writes `github-yaml.yaml`, `op.env`
(commented `op://<vault>/<item>/<field>` placeholders only; no S3 lines in
git mode), `defaults.yaml`, `repos/`, `org/` (orgs), `.gitignore` (with
`.state/`, and for `--visibility public` also `op.env` and
`unsupported.txt`), `Taskfile.yml`, `README.md`, `.github/dependabot.yml`
and, for `--kind user` with `--state git`, the CI callers
`.github/workflows/github-as-code.yml`, `rotate-state-key.yml` and
`adopt.yml`; for `--kind org` with `--state git` and `--runner`, outside
`--visibility public`, the same three (see [CI](../../README.md#ci)). The callers pin the
commit of the engine release, which `init` resolves through the Go proxy
and `git ls-remote` before it writes anything, so it needs the network (as
`go get` below does). For an organization without callers it prints why:
no `--runner` (and how to add them later), scope `public`, or state mode s3. `go.mod` and `go.sum` come from
`go mod init <module>` (`--module`, default `github.com/<owner>/github-config`)
and `go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@<version>`.
`init` pins the version the binary reports, which is the version Go records
in the build info. A binary from `go run …@vX.Y.Z` or `go install …@vX.Y.Z`
reports `vX.Y.Z`. A `go build` from a git checkout reports what Go derives
from the commit: a checkout at a release tag reports that tag; a commit
after the latest tag reports a pseudo-version, for example
`v0.3.1-0.<yyyymmddhhmmss>-<12-hex commit>` after `v0.3.0`; either gets
`+dirty` when the tree has uncommitted changes. A build without VCS data
(`-buildvcs=false`) reports `(devel)`, which `init` refuses. Pass
`--engine-version vX.Y.Z` to pin a release.

## `upgrade`

`upgrade` moves a config repo to the running engine version. It reads the
config's version from the `$schema` headers (they must agree; `--from`
overrides), runs the registered YAML migrations between the two (the one
for v0.3.0 adds `ci:` to a user config repo in git mode), and rewrites every
header. For a user config repo in git mode it then re-renders the managed
files from `github-yaml.yaml`: the CI callers and `.github/dependabot.yml`,
pinned to the commit of the running release, which it resolves through the
Go proxy and `git ls-remote` (so it needs the network). Each managed file
records the hash of its render in its first line:

- a file that matches its hash is rewritten, and a missing one is written
  (a deleted caller comes back);
- a file edited by hand is left; the new render goes to `<file>.new` and
  `upgrade` exits 1. Replace the file with it (`mv <file>.new <file>`) and
  run `upgrade` again; a managed file cannot keep a hand edit;
- since v0.5.0 every scope renders `adopt.yml`, so a change of
  `repos.visibility` rewrites it like any caller (before, `upgrade`
  removed it in scope `public`).

The first upgrade from v0.2.6 converts its workflows and takes `ci.runner`
from their `runs-on`; it exits 2 before writing anything when they do not
name one runner, or when `repos.visibility` is `public` and that runner is
not a GitHub-hosted label (see [docs/upgrading.md](../upgrading.md),
"v0.2.6 to v0.3.0"). `upgrade` runs only from a release build (`go tool
github-yaml upgrade` from the config repo). It refuses `(devel)` and
pseudo-version builds, headers that name `main` (pass `--from vX.Y.Z`), and
a config written for a newer release than the engine (`downgrades are not
supported`; to go back, see "Rollback" in [docs/upgrading.md](../upgrading.md)).

## 1Password

Each invocation runs one interactive `op run`. Its failures (a denied
authorization or a timeout) need the owner, and a retry would only raise
another prompt, so they are never retried: `op`'s stderr is passed through
and the command fails once. When `op` cannot start (it is not installed
or not on `PATH`), the CLI prints `<command>: runner: op run could not
start: <cause>` with the hint to install the 1Password CLI (`op`) or pass
`--secrets env`; when `op` exits before github-yaml runs inside it (a
denied authorization, a bad `op://` reference), it prints `op run failed
before github-yaml started` with the hint to fix the `op` error printed
above it or pass `--secrets env`. Both exit 2, a runtime error, whatever
`op`'s own exit code (1 would read as findings).

`--secrets env` (the default when `CI=true` and the env file is absent)
takes the credentials from the environment instead and never runs `op`. CI
uses it.
