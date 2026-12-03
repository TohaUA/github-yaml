# CI for config repositories

Applies to a **user** config repository in **git** state mode (`init --kind
user --state git`) and to an **organization** config repository in **git**
state mode that sets `ci.runner` (`init --kind org --state git --runner
<label>`, or `ci.runner` plus `upgrade`; see
[Organizations](#organizations)). A config repository in s3 state mode, of
either kind, runs locally only.

## Architecture

The engine repository holds three reusable workflows, triggered only by
`workflow_call`:

| Engine workflow | Called by (config repo) | Jobs |
|---|---|---|
| `.github/workflows/ghyaml-plan-apply.yml` | `.github/workflows/github-as-code.yml` (pull requests, pushes to `main`, a daily schedule, `workflow_dispatch`) | `preflight`, `plan`, `apply-skipped`, `apply` |
| `.github/workflows/ghyaml-rotate.yml` | `.github/workflows/rotate-state-key.yml` (`workflow_dispatch`; kind user only) | `preflight`, `rekey` |
| `.github/workflows/ghyaml-adopt.yml` | `.github/workflows/adopt.yml` (`workflow_dispatch`; kind user only, not rendered in scope `public`) | `preflight`, `export-plan`, `open-pr` |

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

Full reference: [docs/reference/ci-workflows.md](reference/ci-workflows.md) and [token permissions](reference/permissions.md).

| Workflow | Input | Type | Meaning |
|---|---|---|---|
| all | `runner` | string, required | `ci.runner` |
| all | `scope` | string, required | `repos.visibility`; see below |
| plan-apply | `approve_digest` | string, default empty | the digest of a held unsafe plan (64 lowercase hex, no `sha256:` prefix) |
| plan-apply | `kind` | string, default `user` | `user` or `org`; must equal `kind` in `github-yaml.yaml` (`inputs.kind`, checked by `validate --ci-kind`) |
| plan-apply | `unsafe` | string, default `hold` | `hold` or `auto`; must equal `ci.unsafe` in `github-yaml.yaml` (default `hold`; checked by `validate --ci-unsafe`). The caller passes it only for `ci.unsafe: auto`. See [Gating](#gating) |
| rotate | `purge_history` | boolean, default false | squash the state branch's history after the rekey |
| adopt | `repos` | string, required | repository names separated by spaces, or `missing`; at most 20 |

| Secret | plan-apply | rotate | adopt | Where it lives |
|---|---|---|---|---|
| `GHYAML_READ_TOKEN` | kind `user` | required | required | repository secret |
| `GHYAML_STATE_KEY` | required | required | required | repository secret |
| `GHYAML_WRITE_TOKEN` | kind `user` | required | — | environment secret of `apply` (and `apply-review`) |
| `GHYAML_STATE_KEY_NEXT` | — | required | — | repository secret, during a rotation only |
| `GHYAML_STATE_REPO` | kind `user`, scope `public` | scope `public` | — | repository secret |
| `GHYAML_READ_APP_CLIENT_ID`, `GHYAML_READ_APP_KEY`, `GHYAML_BILLING_EMAIL` | kind `org` | — | — | repository secrets ([Organizations](#organizations)) |
| `GHYAML_WRITE_APP_CLIENT_ID`, `GHYAML_WRITE_APP_KEY` | kind `org` | — | — | environment secrets of `apply` |
| `GHYAML_READ_APP_ID`, `GHYAML_WRITE_APP_ID` | declared, never read (v0.4.0 names) | — | — | delete them after the upgrade to v0.4.1 |

At the `workflow_call` boundary plan-apply requires only `GHYAML_STATE_KEY`;
each of its jobs checks the names of the caller's kind in its "Secrets
present" step and fails on an empty one.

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
| push, dispatch without `approve_digest` | `main` | unsafe, private repository, `ci.unsafe: hold` (the default) | `apply-skipped` prints the held changes, the digest and the dispatch command; nothing applies |
| push, dispatch without `approve_digest` | `main` | unsafe, private repository, `ci.unsafe: auto`, started and re-run by the owner (kind user) or any run that passed the organization owner check (kind org) | `apply` runs in environment `apply`, as for a safe plan; `apply-skipped` does not run |
| push without `approve_digest` | `main` | unsafe, private repository, `ci.unsafe: auto`, kind user, `github.actor` or `github.triggering_actor` not the owner | as under `hold`: `apply-skipped` prints the held changes, the digest and the dispatch command; nothing applies |
| push, dispatch | `main` | unsafe, public repository | `apply` runs in environment `apply-review` (required reviewer: the owner), whatever `ci.unsafe` says |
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

**A reviewer on `apply-review`.** In a public repository the preflight of
plan-apply and rotate (step "apply-review has a required reviewer"; kind
`user`, not a Dependabot run) reads the environment with the read PAT
(`GET /repos/{repo}/environments/apply-review`, which GitHub lists under the
Actions repository permission, read) and fails unless one of its
`protection_rules` of type `required_reviewers` names a reviewer: an unsafe
plan and the rekey run there, and that reviewer is their only review. A
404 fails with `this repository is public and has no environment
apply-review`, no reviewer with `the environment apply-review has no
required reviewer`, and any other failed call with `cannot read the
environment apply-review with GHYAML_READ_TOKEN` and gh's error. A
repository that is not public makes no such call.

### Unsafe plans applied on merge (`ci.unsafe: auto`)

By default (`ci.unsafe: hold`) an unsafe plan on `main` in a repository that
is not public waits for the dispatch above. With `ci.unsafe: auto` in
`github-yaml.yaml`, every plan on `main` applies, unsafe ones included.

What applies is the plan current at the push or dispatch, not the one the
pull request showed: the push plans against GitHub as it is then, so it
applies anything merged to `main` since, including drift the pull request
did not show. The collaborators and labels resources are authoritative: a
collaborator added on GitHub is removed and a label created there is
deleted (provider 6.13.0: `updateUserCollaboratorsAndInvites` and
`resourceGithubIssueLabelsCreateOrUpdate` remove what the config does not
list), for every repository whose file manages `access` or `labels`. Under `hold` such a change is unsafe and
waits; under `auto` it applies on the next push. The daily drift run
reports it, if it runs first.

**Prerequisite:** a ruleset on `main` that requires a pull request, with no
bypass. Without one, a push straight to `main` applies its unsafe changes
with no pull request at all.

**Who can trigger it.** Kind user: an unsafe plan applies without a digest
only when both `github.actor` (who pushed or merged) and
`github.triggering_actor` (who re-ran it, on a re-run) are the repository
owner (`github.repository_owner`, compared ignoring case). A push by anyone
else, such as an installed App's bot merging its own pull request
(automerge), a deploy key or another user, falls back to `hold`:
`apply-skipped` prints the digest and the owner dispatches it. The
collaborator check cannot see Apps or deploy keys, so this actor check is
what stops them. Kind org: the preflight already requires both actors of a
push or dispatch to be active organization owners, so a push by an App or a
bot fails there.

Then:

- `apply-skipped` never runs for an unsafe plan, and no digest or dispatch
  command is printed: a merged destructive change applies immediately (a
  removed collaborator, a deleted label or ruleset, an archived repository,
  a loosened ruleset), in environment `apply`, with the write credentials
  of that environment. A plan that deletes or replaces a repository still
  fails its stack and never applies
  ([Repositories are archived, never deleted](../README.md#repositories-are-archived-never-deleted)).
- Everything else stays: the apply job plans again and applies only when
  that plan's digest equals the plan job's (and `approve_digest`, when a
  dispatch gives one); pull requests and the drift run never apply; a
  dispatch must come from `main`; the owner dispatch and organization owner
  checks, and the write secrets only in environment `apply`, are unchanged.
  The owner dispatch check covers dispatches only; a push is gated by the
  actor check above.
- In a repository that is public (live visibility), an unsafe plan still
  applies in `apply-review`, after its reviewer.
- `ci.unsafe: auto` is refused in scope `public`: by `validate` (and every
  command that loads `github-yaml.yaml`), and by the preflight, which fails
  a run whose `unsafe` input is `auto` with scope `public`. A public config
  repository keeps its required reviewer.

How the workflow learns it: `upgrade` renders `unsafe: auto` into the
caller's `with:` (only for `auto`, so the caller of a config without the
key is unchanged), and the plan job runs `validate --ci-unsafe <input>`,
which fails when the input differs from `ci.unsafe`; no apply job runs
without that job. Turning it on therefore takes a change to
`github-yaml.yaml` and to a workflow file, both on `main`; with the ruleset
above, both go through a pull request. Set `ci.unsafe`, run `go tool
github-yaml upgrade`, and merge both files in one pull request.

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

## Organizations

An organization config repository in state mode git gets one caller,
`github-as-code.yml`, which passes `kind: org` (`inputs.kind`) to
`ghyaml-plan-apply.yml`. `ci.runner` is required for kind `org`: it is what
turns the caller on, and `init --kind org --state git` without `--runner`,
or an org config without `ci.runner`, has no callers. Org CI is for
`repos.visibility` `private` or `all` only (`ci:` with scope `public` is
refused): the state stays on the config repository's own `tfstate` branch,
encrypted with the state key, exactly as for a user in those scopes, so
the organization passes no `GHYAML_STATE_REPO`. An organization in state
mode s3 has no CI. There is no `rotate-state-key.yml` or `adopt.yml` for an
organization: rotate the state key locally, and adopt with `task
adopt-repo` and a pull request.

Two GitHub Apps split read from write. The CLI does not mint App tokens;
each job mints an installation token with `actions/create-github-app-token`
(pinned by commit, `client-id`, `private-key` and `owner: ${{
github.repository_owner }}`, so the token covers every repository the App
is installed on) right before the step that uses it. The token is that
step's `GITHUB_TOKEN`: the CLI's GitHub reads use it, and git clones and
pushes the state branch with it (an `AUTHORIZATION: basic` header of
`x-access-token:<token>`, the form GitHub documents for HTTP Git access
with an installation token). OpenTofu never gets it; it authenticates as
the App from `GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID` and
`GITHUB_APP_PEM_FILE`.

| Secret | Holds | Where it lives | Used by |
|---|---|---|---|
| `GHYAML_READ_APP_CLIENT_ID`, `GHYAML_READ_APP_KEY` | the read App | repository secret | preflight, Plan, Plan again, Watch workflows; clones the state branch |
| `GHYAML_STATE_KEY` | the state key, `<key-id>:<passphrase>` | repository secret | Plan, Plan again, Apply, Push state |
| `GHYAML_BILLING_EMAIL` | the organization's billing email | repository secret | Plan, Plan again, Apply (`TF_VAR_billing_email`) |
| `GHYAML_WRITE_APP_CLIENT_ID`, `GHYAML_WRITE_APP_KEY` | the write App | environment `apply` | Apply, Push state; pushes the state branch |

**The App's client ID.** A `*_APP_CLIENT_ID` secret holds the App's client
ID (`Iv23…`), shown as Client ID on the App's settings page (organization
settings, Developer settings, GitHub Apps, the App's Edit), not its numeric
App ID; a `*_APP_KEY` secret holds a private key generated on that page.
The token steps pass it as `client-id`: `create-github-app-token` v3
deprecates `app-id` ("Use 'client-id' instead."). OpenTofu gets the same
value as `GITHUB_APP_ID`: the provider uses that string as the `iss` of the
JWT it signs, and GitHub accepts the client ID or the App ID there and
recommends the client ID
([Generating a JSON Web Token (JWT) for a GitHub App](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-json-web-token-jwt-for-a-github-app)).
A local `op.env` may keep the numeric App ID in `GITHUB_APP_ID`; both
work. The v0.4.0 secrets `GHYAML_READ_APP_ID` and `GHYAML_WRITE_APP_ID`
stay declared, so a caller that still passes them is a valid call, but no
step reads them: a caller that passes only them fails Secrets present with
`GHYAML_READ_APP_CLIENT_ID is empty: set GHYAML_READ_APP_CLIENT_ID (the
App's client ID, Iv23…, …)`. A later release removes them from the
declaration; delete the two secrets once the caller is upgraded.

The environment `apply` must be deployable from `main` only, and the two
write secrets must live only there: a repository or organization secret
reaches every job, pull request runs included, so the plan job's Secrets
present step fails (`a write secret of kind org (GHYAML_WRITE_APP_*) is a
repository or organization secret; move it to the environment apply`) when
any of them (`GHYAML_WRITE_APP_CLIENT_ID`, `GHYAML_WRITE_APP_KEY`, or the
v0.4.0 `GHYAML_WRITE_APP_ID`) is set outside the environment. It sees only whether one is set,
never its value. The apply job plans again with the read App (so its
digest matches the plan job's), then mints the write App token and
applies; `apply-all` pushes the state as it goes. Push state, the final
step, mints a write App token of its own (Apply's may be past its hour) and
pushes what is left; see "After exit 75" in the config repository's README
when it fails. The write App never reaches a pull request run. The read App
has Contents write (below), so it can push, also to `main` and to the
`tfstate` branch; a push by anyone other than an active organization owner
never applies (the preflight below). As defense in depth, protect `main`
with a ruleset that requires a pull request, with no bypass.

**Read App permissions.** Repository: Metadata read, Administration read,
Actions read, Contents: read and write (GitHub shows merge settings only to
contents:write, so a plan without it reads every merge setting as unset;
git clones the state branch with it), Issues read, Variables read, Pages
read. Organization: Administration read, Members read, Self-hosted runners
read. Install it on all repositories. With Contents write, the read App can
still push to the organization's repositories; it cannot administer them
or the organization.

**Write App permissions.** Repository: Actions read, Administration read
and write, Contents: read and write (it pushes the state branch of the
config repository), Issues read and write, Pages read and write, Variables
read and write, Metadata read. Organization: Administration read and
write, Members read and write, Self-hosted runners read and write. It must
be installed on the config repository.

**Preflight.** Besides the checks every run makes (a pull request from this
repository, the engine version, the secrets of the kind), the preflight
checks, with a read App token:

- the repository is private or internal, read from `GET /repos/{repo}`
  (`.visibility`; a schedule event carries no repository object). Any other
  value, an empty one or a failed call fails with `an organization config
  repository must be private or internal`;
- every user with write access to it is an active organization owner: each
  entry of `repos/{repo}/collaborators?affiliation=all` (direct grants,
  team grants, the base permission and outside collaborators) whose
  `permissions.push` is not `false` (a missing value counts as write) must
  be in `orgs/{org}/members?role=admin`, and an empty list (the owners
  always appear) fails. Organization owners already hold every power over
  the repository (its secrets, its workflows), so they are the only write
  principals CI accepts. The step prints counts, never a login.
  Installed GitHub Apps and deploy keys are not users, so this check does
  not see them: an App installed with Contents write, or a deploy key with
  write access, can still push a branch;
- every run but the drift schedule and a Dependabot pull request (a push,
  a dispatch or a pull request) was started, and re-run, by an organization
  owner: `orgs/{org}/memberships/{actor}` must be `active` with role
  `admin` for both `github.actor` and `github.triggering_actor`. A push by
  an App's installation token (its actor is the App's bot) fails here, and
  so does a pull request an App opened or pushed to: a pull request's plan
  runs code its branch chose (`go.mod` can replace the engine) while it
  holds the read App key. Open and update pull requests as an organization
  owner. Dependabot's pull requests skip the check: they get no secrets and
  only validate. The drift schedule runs `main`'s code. "Re-run
  this job" on apply reruns apply alone and keeps the preflight's result,
  so the apply job runs the same check again after Plan again, before it
  mints either write App token; Push state runs only after that check
  passed.

**Token lifetime.** An installation token lasts 1 hour. A plan or an apply
step that runs longer than that fails with GitHub's 401 from that point on
(the CLI's reads and git; OpenTofu mints its own App tokens from the key);
the plan job's timeout is longer than an hour, so time the first plan of a
large organization.

**Locking.** The apply jobs run one at a time (the `state` concurrency
group). A local run pushes to the same `tfstate` branch: the push rebases
onto the remote and refuses a state file that changed since its plan
(`state moved`), as for a user config repository.

**Runner.** A runner scale set registered to the config repository alone
(repository level, so no organization runner group is needed); it needs
`bash`, `git`, `gh`, `jq` and `openssl`, and network reach to GitHub.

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
