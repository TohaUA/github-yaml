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
`upgrade` owns them: each starts with a `# Managed by github-yaml <version>
(render sha256:…)` header, and `upgrade` refuses to overwrite a caller whose
content no longer matches its recorded hash (it writes `<file>.new` and exits
1). Change `ci:` in `github-yaml.yaml` and run `go tool github-yaml upgrade`
instead of editing a caller.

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
  watch: []                      # workflows the drift run checks, e.g. [example-user/other-config/github-as-code.yml]
```

A public config repository must use a GitHub-hosted runner (`validate`
refuses a self-hosted one): a self-hosted runner must never run a public
repository's jobs. Runners need `bash`, `git`, `gh` and `jq`; Go and OpenTofu
are installed by the jobs (`setup-go`, `setup-opentofu` at the engine's
`.opentofu-version`).

## Inputs and secrets

| Workflow | Input | Type | Meaning |
|---|---|---|---|
| all | `runner` | string, required | `ci.runner` |
| all | `scope` | string, required | `repos.visibility`; checked against `github-yaml.yaml` |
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
| push, dispatch without `approve_digest` | `main` | unsafe, private repository | `apply-skipped` prints the digest and the dispatch command; nothing applies |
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

**Prevent self-review** on `apply-review`: leave it off. The owner is the one
who triggers and approves; with it on, a public repository's unsafe apply
can never be approved.

## The digest

`plan-all` writes `.plans/changes.txt`, one line per planned change: stack,
resource address, action, and a SHA-256 of the new values with sensitive
values redacted at every depth and provider-computed attributes left out (so
two runs of the same plan agree). It ends `.plans/summary.txt` with `# digest:
sha256:<hex>`: a hash of the summary lines, of `changes.txt`, and of the state
blob each stack planned against. Two plans with equal counts but different
changes, or planned against different state, have different digests.

Cross-check a held plan locally before approving it: `task plan-all --
--classify` prints the same digest when the tree and the state match what CI
planned.

## Adopt

`adopt.yml`, started by the owner from the Actions tab (or `gh workflow run
adopt.yml -f repos="web api"`):

1. **preflight**: the owner started it, the secrets are set, no collaborator
   besides the owner.
2. **export-plan** (read PAT, `contents: read`): `adopt-check` validates the
   names (valid, not already in `repos/` in any case spelling, owned by this
   owner, in this config repository's scope; `missing` resolves to every
   unmanaged repository, empty ones skipped), `export --repo` each, then
   `plan-all --only <names> --require adopt-clean --classify`. The files and
   the summary go to an artifact.
3. **open-pr** (`contents: write`, `pull-requests: write`, no PAT): commits the
   files on branch `adopt/<run id>` and opens a pull request whose body is
   the plan summary. Without "Allow GitHub Actions to create and approve pull
   requests" (Settings, Actions), it prints a compare link instead.

A pull request opened with the workflow's `GITHUB_TOKEN` gets its CI in an
approval-required state: select **Approve workflows to run** on it. If the
approved run reports missing secrets, close and reopen the pull request
(owner action) so the run starts from the owner. Merging applies the
adoption like any change (imports are `class=safe`; a config or state
repository is `unsafe(self)`).

The read PAT runs `export` here. What it cannot read (Actions secret names,
webhooks) is recorded as `unreadable`, never as a change; `export
--check-unsupported` treats such a line as unknown. `missing` lists the
repositories the read PAT can see: give it "All repositories" to adopt by
`missing`.

## Tokens

Both tokens are fine-grained PATs of the owner. The read PAT needs read
permissions plus Contents read and write (GitHub shows merge settings only to
contents:write), and Actions read for `ci.watch`. The write PAT is an
environment secret of the apply environments only. See the README, "CI", for
the permission table.

## Drift and disabled schedules

The daily run plans with `--require no-changes`. GitHub disables a public
repository's scheduled workflows after 60 days without activity, silently.
With `ci.watch` listing such workflows (for example the public config
repository's `github-as-code.yml`), the private config repository's drift run
runs `watch-workflows` and fails when one is `disabled_inactivity` or
`disabled_manually`; re-enable it in that repository's Actions tab. The
engine does not re-enable it (that would need Actions write).

## For engine maintainers

Every step `uses:` in the engine workflows equals a value of
`scaffold.Actions`. A Dependabot bump of a step pin must update
`scaffold.Actions` in the same pull request; the tests compare them.
