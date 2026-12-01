# CI for config repositories

Applies to a **user** config repository in **git** state mode (`init --kind
user --state git`). Organization and S3 config repositories run locally only.

## Architecture

The engine repository holds three reusable workflows, triggered only by
`workflow_call`:

| Engine workflow | Called by (config repo) | Jobs |
|---|---|---|
| `.github/workflows/ghyaml-plan-apply.yml` | `.github/workflows/github-as-code.yml` (pull requests, pushes to `main`, a daily schedule, `workflow_dispatch`) | `preflight`, `plan`, `apply-skipped`, `apply` |
| `.github/workflows/ghyaml-rotate.yml` | `.github/workflows/rotate-state-key.yml` (`workflow_dispatch`) | `preflight`, `rekey` |
| `.github/workflows/ghyaml-adopt.yml` | `.github/workflows/adopt.yml` (`workflow_dispatch`; not rendered in scope `public`) | `preflight`, `export-plan`, `open-pr` |

The config repository keeps only the callers. `init` writes them and
`upgrade` owns them, together with `.github/dependabot.yml`: each managed
file starts with a `# Managed by github-yaml <version> (render sha256:…)`
header. Change `ci:` in `github-yaml.yaml` and run `go tool github-yaml
upgrade` instead of editing a caller. On each run `upgrade`:

- rewrites a managed file whose content matches its recorded hash, and
  writes one that is missing (a deleted caller comes back);
- leaves a managed file that was edited by hand, writes the new render
  beside it as `<file>.new` and exits 1. A caller cannot keep a hand edit:
  replace it with the render (`mv <file>.new <file>`) and run `upgrade`
  again. Editing the file and deleting `<file>.new` gives the same conflict
  on the next run;
- removes `adopt.yml` when `repos.visibility` is now `public` (`removed
  .github/workflows/adopt.yml`); a hand-edited one is left and reported
  (exit 1) until the owner deletes it. A file at that path without the
  managed header is not touched.

Each caller pins its engine workflow by the commit of the engine release in
the config repository's `go.mod` (`uses: <owner>/github-yaml/.github/workflows/<file>@<sha> # <version>`).
Every engine job checks that `go tool github-yaml` (from `go.mod`) has the
same release as the workflow's `ENGINE_VERSION` (prerelease suffix dropped)
and fails otherwise: upgrade `go.mod` and the callers together with `go tool
github-yaml upgrade`.

```yaml
# github-yaml.yaml
ci:
  runner: ubuntu-latest          # or a self-hosted label set, e.g. example-runner-set
  watch: []                      # workflows the drift run checks, e.g. [other-config/github-as-code.yml]
```

A `ci.watch` entry is `<repo>/<workflow file>` (`.yml` or `.yaml`), a
repository of the same owner; an entry with the owner in front
(`<owner>/<repo>/<file>`) is refused.

With `repos.visibility: public`, `ci.runner` must be one of GitHub's hosted
Ubuntu labels: `ubuntu-latest`, `ubuntu-NN.NN` or `ubuntu-NN.NN-arm` (for
example `ubuntu-24.04-arm`). `validate`, `init --runner` and `upgrade`
refuse any other value there: a self-hosted runner must never run a public
repository's jobs. The rule compares the name only, so do not give a
self-hosted runner set one of those names. In every scope `ci.runner` is one
label (letters, digits, `.`, `_`, `-`), never `self-hosted` and never
`ubuntu-slim`: GitHub ends a job on that single-CPU runner after 15 minutes,
and a plan or an apply can take longer.

Runners need `bash`, `git`, `gh`, `jq` and `openssl`; Go and OpenTofu are
installed by the jobs (`setup-go`, `setup-opentofu` at the engine's
`.opentofu-version`).

## Inputs and secrets

| Workflow | Input | Type | Meaning |
|---|---|---|---|
| all | `runner` | string, required | `ci.runner` |
| all | `scope` | string, required | `repos.visibility`; see below |
| plan-apply | `approve_digest` | string, default empty | the digest of a held unsafe plan (64 lowercase hex, no `sha256:` prefix) |
| rotate | `purge_history` | boolean, default false | squash the state branch's history after the rekey |
| adopt | `repos` | string, required | repository names separated by spaces, or `missing`; at most 20 |

| Secret | plan-apply | rotate | adopt | Where it lives |
|---|---|---|---|---|
| `GHYAML_READ_TOKEN` | required | required | required | repository secret |
| `GHYAML_STATE_KEY` | required | required | required | repository secret |
| `GHYAML_WRITE_TOKEN` | required | required | — | environment secret of `apply` (and `apply-review`) |
| `GHYAML_STATE_KEY_NEXT` | — | required | — | repository secret, during a rotation only |
| `GHYAML_STATE_REPO` | scope `public` | scope `public` | — | repository secret |

What each workflow does with `scope`:

- **plan-apply**: the `plan` job runs `validate --ci-scope <scope>`, which
  fails when `scope` differs from `repos.visibility` in `github-yaml.yaml`;
  no apply job runs without that job. In scope `public`,
  `GHYAML_STATE_REPO` must be set and the plan job does not list the held
  changes. In scope `public`, or when the repository is public, a failed
  state push uploads nothing (a public repository's artifacts are public); elsewhere the apply job
  uploads the encrypted state files as the artifact `encrypted-state`
  (7 days).
- **adopt**: `preflight` refuses scope `public` (and a config repository
  that is public, whatever the scope); `export-plan` runs `validate
  --ci-scope <scope>`.
- **rotate**: `scope` is not compared with `github-yaml.yaml`. It only
  decides whether `GHYAML_STATE_REPO` must be set (scope `public`). `rekey`
  itself reads `repos.visibility` from `github-yaml.yaml`.

Secrets are passed by name (never `secrets: inherit`); an environment secret
resolves inside the called job that sets `environment:`. A secret the caller
does not pass arrives empty without an error, so every job checks that each
secret it needs is set before using it.

## Gating

The plan job runs `plan-all --secrets env --log summary --classify` and
outputs `changes`, `class` (`safe` or `unsafe`) and `plan_digest`.

| Event | Ref | Plan | Result |
|---|---|---|---|
| pull request (same repository) | PR | changes | plan only |
| pull request from a fork | — | — | refused in preflight |
| push, dispatch without `approve_digest` | `main` | safe | `apply` runs in environment `apply` |
| push, dispatch without `approve_digest` | `main` | unsafe, private repository | `apply-skipped` prints the held changes, the digest and the dispatch command; nothing applies |
| push, dispatch | `main` | unsafe, public repository | `apply` runs in environment `apply-review` (required reviewer: the owner) |
| dispatch with `approve_digest` | `main` | any | `apply` runs only if `approve_digest` equals the plan job's digest; otherwise it fails before applying |
| any | not `main` | — | no apply job |
| schedule | `main` | — | drift: `--require no-changes`, never applies |

Every apply plans again first and applies only when that plan's digest
equals the plan job's (and the approved one, when given): a plan the owner
did not see is never applied. The owner applies a held unsafe plan with:

```sh
gh workflow run github-as-code.yml --ref main -f approve_digest=<hex>
```

Where the scope and the repository are both not public, the plan job's
summary lists the held changes (`.plans/changes.txt`) and `apply-skipped`
prints them, up to 96 KiB; above that `apply-skipped` prints `changes.txt is
larger than 96 KiB, the most apply-skipped can print; see the plan job
summary` instead. Elsewhere neither job shows them.

**Prevent self-review** on `apply-review`: leave it off. The owner is the one
who triggers and approves; with it on, a public repository's unsafe apply
can never be approved.

## The digest

`plan-all` writes `.plans/changes.txt`, one line per planned change: stack,
resource address, action, and a SHA-256 of the new values with sensitive
values redacted at every depth and provider-computed attributes left out (so
two runs of the same plan agree). It ends `.plans/summary.txt` with `#
retries: <n>, waited: <d>` and, as its last line, `# digest: sha256:<hex>`: a
hash of the summary's stack lines, of `changes.txt`, and of the state blob
each stack planned against. `plan-all` prints the same value on stdout as
`digest: sha256:<hex>`, after its `retries: <n>, waited: <d>` line. A later single `plan` drops the `# digest`
line from `summary.txt`. Two plans with equal counts but different
changes, or planned against different state, have different digests.

Cross-check a held plan locally before approving it: `task plan-all --
--classify` prints `digest: sha256:<hex>` with the same value when the tree
and the state match what CI planned. Pass the 64 hex digits, without
`sha256:`, as `approve_digest`.

## Adopt

`adopt.yml`, started by the owner from the Actions tab (or `gh workflow run
adopt.yml -f repos="web api"`):

1. **preflight**: the owner started it, the secrets are set, no collaborator
   besides the owner (listed with the workflow's own `GITHUB_TOKEN`, not a
   PAT).
2. **export-plan** (read PAT, `contents: read`): `adopt-check` validates the
   names (valid, not already in `repos/` in any case spelling, owned by this
   owner, in this config repository's scope; `missing` resolves to every
   unmanaged repository, empty ones skipped), `export --repo` each, then
   `plan-all --only <names> --require adopt-clean --classify` (`plan-all`
   refuses an empty `--only`, exit 2, rather than plan every stack). The
   files and the summary go to an artifact.
3. **open-pr** (`contents: write`, `pull-requests: write`, no PAT): commits the
   files on branch `adopt/<run id>-<run attempt>` (a re-run pushes its own
   branch; nothing deletes the earlier one) and opens a pull request whose
   body lists every name and the plan summary. The title is `adopt: <names>`,
   cut to at most 120 characters as `adopt: <first names> and <n> more`.
   When `gh pr create` fails, the job still succeeds: the branch stays
   pushed, and a warning and the job summary carry gh's error and a compare
   link to open the pull request by hand. `gh pr create` fails this way
   while "Allow GitHub Actions to create and approve pull requests"
   (Settings, Actions, General) is off.

A pull request opened with the workflow's `GITHUB_TOKEN` gets its CI in an
approval-required state: select **Approve workflows to run** on it. If the
approved run reports missing secrets, close and reopen the pull request
(owner action) so the run starts from the owner. Merging applies the
adoption like any change (imports are `class=safe`; a config or state
repository is `unsafe(self)`).

The read PAT runs `export` here. What it cannot read (Actions secret names,
webhooks) is recorded as `unreadable`, never as a change; `export
--check-unsupported` treats such a line as unknown, leaves it out of the
comparison and names it on stderr (`export: <stack>: <item>: not readable,
not compared`). `missing` lists the
repositories the read PAT can see: give it "All repositories" to adopt by
`missing`.

## Tokens

Both tokens are fine-grained PATs of the owner. The read PAT needs read
permissions plus Contents read and write (GitHub shows merge settings only to
contents:write), and Actions read for `ci.watch`. The write PAT is an
environment secret of the apply environments only. See the README, "CI", for
the permission table.

The preflight's collaborator check uses the workflow's own `GITHUB_TOKEN`
(GitHub lists "List repository collaborators" under the Metadata repository
permission, read, for installation access tokens), so no PAT needs the
config repository for it. The read PAT still needs the config repository
where the plan reads it: in scope `private` or `all` the state branch is on
it, and its stack when `repos/` manages it.

## Drift and disabled schedules

The daily run plans with `--require no-changes`. GitHub disables a public
repository's scheduled workflows after 60 days without activity, silently.
With `ci.watch` listing such workflows (for example the public config
repository's `github-as-code.yml`), the private config repository's drift run
runs `watch-workflows --secrets env` and fails (exit 1, one `error:` line
per workflow) when one is not `active`: for `disabled_inactivity` or
`disabled_manually` the line ends in the command that enables it again (`gh
workflow enable <file> -R <owner>/<repo>`), and a workflow that is not found
or not readable is an error too (the read PAT needs Actions: read on that
repository). The engine does not re-enable it (that would need Actions
write). The step passes only the read PAT: with `--secrets env`,
`watch-workflows` needs the token and nothing else (no state key).

## For engine maintainers

Every step `uses:` in the engine workflows equals a value of
`scaffold.Actions`. A Dependabot bump of a step pin must update
`scaffold.Actions` in the same pull request; the tests compare them.
