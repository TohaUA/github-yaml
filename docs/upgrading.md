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

- Dependabot `gomod` PR. The `.github/dependabot.yml` that `init` writes
  already has `allow: dependency-type: all`; a config repo not made by `init`
  needs it, because `go get -tool` records the engine as `// indirect`.

  The pull request moves `go.mod` and `go.sum` only, which is half an
  upgrade: the `$schema` headers and, in a user config repo in git mode,
  the CI callers still name the old release, so every CI job of that pull
  request fails its engine-version check. Check out its branch, run the
  manual steps below with the version it names, and push the result.
- The engine's updater. For a config repository with CI, set
  `ci.engine_updates: updatecli` in `github-yaml.yaml` and run upgrade. It
  renders the caller `.github/workflows/updatecli-engine.yml`, pinned to the
  same release commit as the other callers, and makes Dependabot ignore
  only the engine module. Weekly, the updater finds the next stable
  release, runs the steps below in a job without credentials, checks the
  result, and opens one pull request with the whole upgrade: `go.mod`,
  `go.sum`, the config files and the callers together. It needs its own
  GitHub App and the environment `engine-update`; it never merges or
  applies, and you start the pull request's plan yourself by closing and
  reopening it. [Engine updates](ci.md#engine-updates) has the setup, the
  review and what happens on repeated runs. To opt out, remove the key (or
  set `dependabot`) and run upgrade: the caller and the ignore go, and
  Dependabot bumps the engine again.
- Manually, with the scaffolded Taskfile:

  ```sh
  task upgrade -- vX.Y.Z   # go get -tool …@vX.Y.Z, go mod tidy, upgrade, validate
  task verify              # unmanaged, plan-all --require no-changes, export --check-unsupported
  git status --short       # read what the upgrade changed; it can write new files
  git add -A && git commit -m "engine: vX.Y.Z"
  ```

  `changed` maps a `go.mod` or `go.sum` change to every stack; `task verify`
  with all `No changes.` means the update is safe. `git commit -a` would
  leave out a file `upgrade` wrote for the first time (a new workflow, or a
  new `dependabot/<repo>.yaml`).

## What `upgrade` writes

`go tool github-yaml upgrade` runs the registered YAML migrations and
rewrites the `$schema` header of every YAML file. It can create
`dependabot/<repo>.yaml` files, one for each `repositories:` entry it moves
out of `dependabot-policy.yaml`. For a user config repo in
git mode it also re-renders the managed files from `github-yaml.yaml`: the
callers in `.github/workflows/` (`github-as-code.yml`,
`rotate-state-key.yml`, `adopt.yml`), pinned to the commit of the release
in `go.mod`, and `.github/dependabot.yml`. This step needs the network.
Each managed file carries the hash of its render in its first line:

| The file is | `upgrade` |
|---|---|
| unchanged since its render | rewrites it when the render differs |
| missing (deleted) | writes it again |
| edited by hand | leaves it, writes `<file>.new`, exits 1 |
| `adopt.yml` after `repos.visibility` became `public` | rewrites it with the public-scope render (since v0.5.0; before, `upgrade` removed it); a hand-edited one gets `adopt.yml.new`, exit 1 |

After a conflict, replace the file with the render (`mv <file>.new <file>`)
and run `upgrade` again. A managed file cannot keep a hand edit; what a
caller takes from `github-yaml.yaml` is `ci.runner`, `repos.visibility` and
`ci.unsafe` (`auto` renders `unsafe: auto` into the caller's `with:`,
`hold` no `unsafe:` line; the header comment and the `approve_digest`
description differ too). Changing `ci.unsafe` therefore rewrites
`github-as-code.yml` on the next `upgrade`, and an `unsafe:` line added by
hand is a hand edit (`<file>.new`, exit 1).
With `repos.visibility: public`, `upgrade` refuses a `ci.runner` that is not a
GitHub-hosted label (exit 2, nothing written).

## Breaking changes cost config repos little

The engine owns the OpenTofu roots, so `moved` blocks fix state addresses on
the next apply. `github-yaml upgrade` runs registered YAML migrations (an old
key is accepted with a warning for one release, then removed), rewrites
`$schema` headers and re-renders the CI callers (see "What `upgrade`
writes").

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
fixture, except `expected.json` under `-update`. A committed fixture is
not edited by hand either, with one owner-approved exception: for v0.3.0,
which turned three v0.2.x warnings into errors, `compat/v0.2.0` quotes
`fork.sync: "off"` in `repos/forked.yaml` and sets
`community.private_vulnerability_reporting: null` in `repos/envs.yaml` (a
private repository), so it validates against v0.3.0; its `expected.json`
did not change. For v0.5.0, which removed `features.downloads`, the
`compat/v0.1.0` to `compat/v0.4.0` fixtures lose the line
`downloads: true` in `repos/protected.yaml`, so they validate before the
migration. Removing the line changes no planned value by itself, but
v0.5.0 regenerated all four `expected.json` files, because the module
plans differently: on every repository that is not archived,
`github_repository.this` shows `has_downloads` null (no longer managed)
and `vulnerability_alerts` false. That false is the mock provider's value
for an Optional+Computed attribute the module no longer sets, not a
planned change on GitHub. A new
`module.repository.github_repository_vulnerability_alerts.this[0]` carries
the YAML's `enabled` (true in these fixtures). Nothing else moved. Each
minor release adds its own `compat/<v>/`, generated
once with `go test ./internal -run TestCompat -update` and reviewed as data in
the commit diff; patch releases add none. One patch release regenerates
existing ones, an owner-approved exception: v0.4.3 removes
`archived/module.repository.github_repository_dependabot_security_updates.this[0]`
(`enabled: false`) from the `expected.json` of `compat/v0.1.0`, `v0.2.0`,
`v0.3.0` and `v0.4.0`. `TestCompat` plans with an empty import map, so every
fixture repository is one the plan creates, and since v0.4.3 a new
repository with `security.vulnerability_alerts` and
`security.dependabot_security_updates` both false gets no such resource. A
repository whose state holds it, or one being adopted, still plans it, so an
existing config plans no change. The test skips when `tofu` is
not on `PATH`; CI has it.

## Version checks

The CLI refuses to run if the installed OpenTofu (`tofu version`) is outside
the engine's `required_version`. It never runs `terraform`.

## v0.9.0 to v0.9.1

A patch release with no migration. `upgrade` changes the engine pin and the
version in each managed file's header. The callers get no new input, secret
or permission.

One kind of plan reads differently: an update of a ruleset that is active
before and after, whose bypass actors the plan token cannot read, and that
changes more than them ([Organizations](ci.md#organizations)).

- When its other changes do not loosen it, its reason is
  `ruleset-bypass-unreadable` instead of `ruleset-weakened`. The plan is
  still unsafe and is held or applied as before.
- It now warns `bypass actors not compared`, as a ruleset left out of the
  plan already did.
- The class reason is part of the plan digest, so approve such a plan held
  under v0.9.0 again, with the digest of its new plan.

A ruleset that is not active both before and after keeps its class; its plan
only gains the same warning. Every other plan is unchanged.

## v0.8.0 to v0.9.0

A minor release with no new migration. `upgrade` changes the engine pin and
the version in each managed file's header, and still moves any
`repositories:` entry of `dependabot-policy.yaml`, as since v0.8.0. The
callers get no new input, secret or permission unless you set one of the two
new keys.

Both keys are new in the schema, so a v0.8.x engine refuses them. Upgrade
to v0.9.0 first, then set a key and run `upgrade` again.

One change reaches every kind `user` config repository
([Reviewing the pull request](ci.md#reviewing-the-pull-request)):

- Preflight's new step **Pull request started by the owner** fails a pull
  request run whose actor or re-runner is not the repository owner, before
  checkout and before any secret. A pull request's plan runs the branch's
  code with the read token and the state key, and a writer that is not a
  user (an installed App with Contents write, a deploy key) is not in the
  collaborator list preflight already checks.
- Two runs pass as before: Dependabot's, which is validate only and gets no
  secret, and the adopt pull request `ghyaml-adopt.yml` opens from an
  `adopt/` branch, which runs once you approve it.
- Any other pull request run that an App or a bot started, by opening the
  pull request or by pushing to it, is now red. Review the diff, then close
  and reopen the pull request: the reopening run is yours and plans like
  any pull request of yours.
- Kind `org` is unchanged: its existing organization owner check already
  covers this.

GitHub Apps for the Dependabot step, opt-in
([Dependabot](dependabot.md#github-apps-for-the-dependabot-step)):

- Set `ci.dependabot_apps: true` and run `upgrade`: the plan-apply caller
  then passes `dependabot_apps: true` and four secrets. Commit the caller
  with the config change.
- Create two Apps without a webhook and install them on the repositories
  that select `dependabot.ecosystems`. The Dependabot read App needs
  Metadata, Contents and Issues: read. The Dependabot write App needs
  Metadata: read, and Contents, Pull requests and Issues: read and write.
- `GHYAML_DEPENDABOT_READ_APP_CLIENT_ID` and `GHYAML_DEPENDABOT_READ_APP_KEY`
  are repository secrets. `GHYAML_DEPENDABOT_WRITE_APP_CLIENT_ID` and
  `GHYAML_DEPENDABOT_WRITE_APP_KEY` are secrets of the environment `apply`,
  and of `apply-review` where the repository has one. A write App secret
  stored as a repository or organization secret fails Secrets present.
- The run's other tokens then need no Pull requests permission for the
  Dependabot pull request, which the write App's bot opens.
- Each token lasts one hour and one is minted per step, so a Plan or an
  Apply that runs longer fails at the Dependabot step of a later stack; run
  the workflow again to finish.
- Preflight's warning about labels a live Dependabot file names keeps the
  run's read token: it reads the file of every repository, selected or not.
- Local runs keep the token from `op.env` unless
  `GITHUB_YAML_DEPENDABOT_TOKEN` is set. The CLI does not mint App tokens.
- To opt out, remove the key and run `upgrade`.
- Not confirmed on a canary: the two permission sets, which come from
  GitHub's REST permission tables, and the failure of a selected repository
  the Apps are not installed on.

The engine's updater, opt-in ([Engine updates](ci.md#engine-updates)):

- Set `ci.engine_updates: updatecli` and run `upgrade`: it renders
  `.github/workflows/updatecli-engine.yml` and adds an `ignore` of the
  engine module to `.github/dependabot.yml`. Every other Go dependency is
  still Dependabot's. `validate` fails while the key, the caller and the
  ignore disagree.
- Create the update App, installed on the config repository only, with
  Contents, Pull requests and Workflows: read and write. Create the
  environment `engine-update` with `main` as its only deployment branch,
  and store `GHYAML_UPDATE_APP_KEY` there **only**: the updater's first job
  fails while the key is also a repository or organization secret.
  `GHYAML_UPDATE_APP_CLIENT_ID` may sit beside it or be a repository
  secret.
- The updater runs weekly or from a dispatch, on `main`. Two jobs without
  secrets find the release and generate the upgrade; the third checks the
  patch with `update-check` from the engine `main` already pins, and only
  then mints the App token and pushes `engine-update/<version>`.
- The update pull request's first run is red by design (the owner check
  above). Review the diff, close and reopen, and merge only a plan without
  unexpected changes. Nothing merges or applies by itself.
- A failed upgrade publishes nothing: a hand-edited managed file (a
  `<file>.new`), a failed `validate`, or a second pass that changes the
  tree. That upgrade is yours to do by hand, as before.
- The branch is the updater's while its tip is the commit the updater
  wrote. A run fails and changes nothing once somebody else pushed to it,
  and a release whose pull request you closed is not proposed again
  ([Branches and repeated runs](ci.md#branches-and-repeated-runs)).
- `update-check` knows only the rules of the release before the upgrade. A
  release that adds or drops a managed file, changes the header form or
  changes a caller's triggers is upgraded by hand once.
- The first release the updater can propose is the one after v0.9.0: the
  caller exists only once the config repository is at v0.9.0.
- To opt out, remove the key (or set `dependabot`) and run `upgrade`: the
  caller and the ignore go, and Dependabot bumps the engine again.
- Not confirmed on a live repository: a run of the three jobs with a real
  update App and environment; that a reopened pull request's run has the
  owner as its actor and an App-opened one the App; and the kind `org`
  route, which is covered by tests of the scripts only.

The CLI:

- `update-resolve` and `update-check` are new. They are the updater's, and
  `update-check` exits 1 with one line per finding.
- `GITHUB_YAML_DEPENDABOT_TOKEN`, when set, is the token of the Dependabot
  step and of nothing else.

## v0.7.1 to v0.8.0

A minor release. The callers are unchanged: no new input, secret or
permission. `upgrade`
changes the engine pin and the version in each managed file's header, and
moves the Dependabot overrides in `dependabot-policy.yaml` (below). The plan
digest is unchanged, so a plan held under v0.7.x stays valid: dispatch it
with its `approve_digest` as before.

The config repository's `README.md` is written by `init` once and is not
managed by `upgrade`, so an existing config repository keeps its old text,
which still says the apply job plans again and that a pull request plans
every stack. [docs/ci.md](ci.md) describes the new behaviour; a config repo
initialised by this release gets the new text.

What changes in CI ([One plan per run](ci.md#one-plan-per-run)):

- Where the scope and the repository are both not public, a push or
  dispatch on `main` plans once. The plan job seals `.plans` with the state
  key and uploads it as the artifact `plans-<run attempt>` (1 day); the
  run's first apply downloads it by ID, unpacks it (refused unless its
  digest is the plan job's) and applies those plans, without the step Plan
  again, so it takes one plan instead of two.
- In scope `public` or a public repository nothing changes: no plans are
  uploaded, and the apply job plans again.
- Only a run's first apply uses the saved plans. "Re-run this job" or
  "Re-run failed jobs" on apply plans again, as before, and refuses when
  the plan changed since the plan job (after a partial apply, for
  example). After a `state not pushed`, follow "After exit 75" in the
  config repository's README instead of re-running.
- A change made on GitHub between the plan and apply jobs is no longer
  re-checked before apply.

Pull requests ([docs/ci.md](ci.md#architecture)):

- A pull request plans only the stacks its changed files feed (`changed
  --base HEAD^1`), and its summary lists only those; one that touches only
  files no stack reads plans nothing. Pushes, dispatches and the daily run
  still plan every stack.
- `changed` now runs on every pull request, so a pull request that deletes
  a repo file without a tombstone, or renames one without a marker, fails
  its plan job with `changed`'s message instead of planning.
- Known limitation: a kind `user` pull request that only forgets a
  repository (a tombstone and nothing else) feeds no stack, so it plans
  nothing and its orphan check moves to the push run.

Dependabot overrides move to `dependabot/<repo>.yaml`
(see [Dependabot](dependabot.md)):

- `upgrade` moves each `repositories.<repo>` entry of
  `dependabot-policy.yaml` to `dependabot/<repo>.yaml`, with a
  `dependabot-repo` header, and leaves only the shared keys in the policy.
  The rendered Dependabot files are unchanged, so plans show no change. The
  new files are untracked: read `git status --short`, then `git add -A`.
- `upgrade` moves `repositories:` entries on every run, also when the config
  is already at v0.8.0. `github-yaml upgrade` is therefore the fix for the
  deprecation warning, the both-places refusal and the `rename` refusal below.
- `repositories:` still works in v0.8.x, with a `validate` warning, and
  will be removed in a later release. A repository with both
  `dependabot/<repo>.yaml` and a `repositories` entry is refused.
- `upgrade` refuses a `dependabot-policy.yaml` that uses YAML anchors,
  aliases or merge keys, which `validate` already refuses: inline them,
  then run `upgrade` again.
- `dependabot/<repo>.yaml` without `repos/<repo>.yaml` is a `validate`
  error, including an entry that `upgrade` moved for a repository that no
  longer has a file. `upgrade` prints a `note:` for each such file: delete it
  (or rename a case-only mismatch) before pushing.
- Rolling back to v0.7.x means reverting the upgrade commit, so that
  `repositories:` comes back, not only the `go.mod` and workflow pin. v0.7.x
  does not read `dependabot/` and only warns on newer headers, so its next
  plan would ignore the overrides, and an apply would propose the shared
  policy's file for every overridden repository.
- A pull request that edits `dependabot/<repo>.yaml` plans only that
  repository's stack.
- `rename` moves the file and `forget` removes it. During v0.8.x, `rename`
  refuses a repository that still has a `repositories` entry (for either
  name) until `upgrade` runs.
- The config README is not managed by `upgrade`, so the rename and forget
  staging lines in an existing config repository still omit `dependabot`.
  Both commands stage their own `dependabot/` change (`rename` with
  `git mv`, `forget` with `git rm --cached`), so those old lines still
  commit a consistent tree. The README's moved-visibility flow does not
  carry the Dependabot selection to the target config repository; new
  READMEs show the steps.

The CLI and its docs ([#48](https://github.com/TohaUA/github-yaml/pull/48)):

- `github-yaml help [command]` is new. The usage now lists each command
  with a one-line summary; a command's flags are under `<command> -h`.
  Every command takes the same arguments and exits with the same codes as
  before.
- [docs/reference/](reference/) holds pages generated from the code: the
  CLI, exit codes, permissions, the CI workflows, plan output and one page
  per config file. Every schema key has a description, which editors show
  through the `$schema` header.

## v0.6.0 to v0.7.0

A minor release with no migration. Every new file and key is optional: a
config repo that adds none of them plans as before, makes no new GitHub
request and needs no new permission. Plans held under the previous release
stay valid, because the plan digest covers the plans, not the apply order.
`plan-all` order and `.plans/summary.txt` are unchanged, and so is
`changes.txt` for a config repo that does not opt in to `oidc` (an opted-in
org's lists the inclusion changes). One `validate` check is new (below); it
refuses only a config whose apply could not succeed under this release.

- **`apply-all` applies the org stack first**, then the repo stacks (it
  applied the repo stacks first). It still stops at the first failure, so
  a failed org apply applies no repo; the state of the stacks it started is
  still committed and pushed.
- A change that adds a team in `org/teams.yaml` and grants it access in a
  repo file now applies in one run.
- Deleting a team while dropping its repo access in the same run is safe:
  the org deletes the team, then the repo's collaborators update lists the
  teams GitHub has at apply time and removes only those.
- Turning Actions off for the organization while a repo file still manages
  that repository's Actions settings fails the repo apply, as it did before.
- **New `validate` refusal:** in an organization config with
  `org/teams.yaml`, a repo's effective `access.teams` key (`defaults.yaml`
  included, except for an archived repository) that `teams.yaml` does not
  list, ignoring case, is an error: `access.teams.<slug>: team not in
  org/teams.yaml (teams are authoritative; add it there or remove it here)`.
  Without `org/teams.yaml`, teams are unmanaged and nothing is checked.
  Such a config did not plan clean before either: a team that exists on
  GitHub but not in `teams.yaml` already fails the org plan (`unmanaged`),
  and a grant to a team that does not exist fails the repo apply.
- **Deleting an opt-in file is not an opt-out.** Once
  `org/custom-properties.yaml` or `org/rulesets.yaml` exists, deleting it
  (or emptying it) plans the deletion of everything it managed: every
  definition (which clears that property on every repository) or every
  ruleset. The plan is held as `unsafe(delete)`; do not approve it unless
  the deletion is meant. `forget` retires repositories only, so there is
  no command that stops managing these without deleting them: keep the
  file. Removing an `oidc` key, by contrast, only stops managing it.
- **Adoption can opt in to a permission.** An adoption `export --org` run
  with a token that can read org rulesets writes `org/rulesets.yaml` when
  the organization has `branch` or `tag` rulesets. From then on, the token
  CI plans with needs organization Administration (read and write, per
  GitHub's permission data), or the org plan fails.

### Custom properties

Every existing file stays valid and nothing is migrated: the new file
and key are optional.

- Custom properties are opt-in: a config repo is opted in while
  `org/custom-properties.yaml` exists. Without the file nothing changes,
  and no permission is needed: no plan reads the definitions or the
  values, no plan or plan output differs, and `export`, `export --check`,
  `export --check-unsupported` and `unsupported.txt` are as before
  (`org: org custom properties: <n> (not managed)` stays).
- `org/custom-properties.yaml` (orgs only, schema `custom-properties`)
  manages the organization-level custom property definitions. Once it
  exists, even as `{}`, it is authoritative: a live organization-level
  definition it does not list fails the org plan (`unmanaged`), and a
  definition removed from it is deleted on GitHub, which clears that
  property's values on every repository. Enterprise-level definitions are
  never managed. To opt in, create the file (`{}` is enough), then run
  `task accept-org` (it fills the file from GitHub) and `task accept --
  <repo>` for each repository with values. A first `export --org` into a
  config repo without `org/org.yaml` (adoption) writes the file itself
  when the organization has a definition.
- `custom_properties` in `repos/<repo>.yaml` and `defaults.yaml` (orgs
  only) sets a repository's values: a string, `true`/`false` for
  `true_false`, a list for `multi_select`. Opted in, git is the source of
  truth: a live value of a property the file defines that neither file
  sets, and that the stack's state does not hold, is cleared by the plan
  (the API step sends `null` for it after the OpenTofu apply; unsafe,
  `property-cleared`). Run `task accept --
  <repo>` (or add the value to YAML) before planning to keep a live value.
  A required property's value cannot be cleared on GitHub: one equal to
  the property's `default_value` is accepted, and any other still fails
  the repo plan (`live values of required custom properties not in the
  repo file or defaults.yaml`; set it in YAML). A value the state holds
  that the YAML dropped is a planned delete (unsafe), not a clear. Export
  writes the values once opted in.
- A `default_value` is allowed only with `required: true`: GitHub refuses
  a default on a definition that is not required (422 `Validation failed:
  Default value must be empty`, verified against the GitHub REST API on
  2026-12-05). `validate`, the schema and the org module refuse it.
- A `value_type` change replaces the definition: GitHub cannot change a
  type (422 `Value type cannot be changed`, verified against the GitHub
  REST API on 2026-12-05), so the org plan passes `-replace` for it. The
  delete clears the property's value on every repository until the repo
  stacks set it again after the org stack is applied. The plan is unsafe
  (`replace`).
- Property names are matched case-insensitively by GitHub (verified
  against the GitHub REST API on 2026-12-05) but by exact name by the
  provider's value reads, so a YAML name that differs from the live one
  only in case fails the plan (`use the live spelling`).
- A `true_false` or `multi_select` definition cannot have a
  `default_value`, and so cannot be `required: true` (GitHub requires a
  default for a required property): `validate` and the org module refuse
  it, and an opted-in or adopting `export --org` fails on a live one,
  naming the property. The provider (integrations/github v6.13.0) reads
  these defaults back as empty, so they would plan an update on every run.
  Use `single_select` with `allowed_values: ["true", "false"]` for a
  `true_false` with a default; leave a `multi_select` default out. Before
  opting in, remove such a default on GitHub (or redefine the property).
  The restriction lifts once the provider reads these defaults back.
- A change to `org/custom-properties.yaml` re-plans every repo stack.
- A repo stack whose state holds a value of a property the file no longer
  defines forgets it (planned in a stack root, never destroyed), so the
  value stays on GitHub.
- `--classify` gains `property-changed`: a definition update that changes
  `value_type`, `required`, `default_value` or `values_editable_by`, or
  removes an allowed value (a `value_type` change is normally a replace,
  `replace`). `values_editable_by` omitted from the file keeps GitHub's
  value; GitHub always reports it (verified against the GitHub REST API on
  2026-12-05), and export writes it. A repository's value changed, or set
  on a repository the plan does not create, is `property-changed` too: a
  value decides which organization rulesets select the repository and its
  `repo_property_<name>` OIDC claims. Opting in by setting a value in
  `defaults.yaml` therefore holds every repo plan for review once; values
  imported unchanged (`task accept`) are safe.
- `--classify` gains `property-cleared`: a repository custom property
  value the API step clears because the YAML does not set it.
- Opted in, `export` of a repository fails when the token cannot read the
  repository's custom property values or the organization's definitions
  (403/404), naming the repository and the permission, instead of writing
  no values: the next plan would clear every live value.
- **Permissions, only when opting in.** The read App or token needs the
  organization "Custom properties" read permission for the definitions
  (`GET /orgs/{org}/properties/schema`); a repository's values
  (`GET /repos/{owner}/{repo}/properties/values`) need only Metadata read.
  The write App also needs organization "Custom properties" admin and
  repository "Custom properties" read and write to apply definitions and
  to set and clear values ([docs/ci.md](ci.md#organizations)). Add them before creating the
  file. The names come from GitHub's permission data
  (github/docs@65078419f0c9041fbb2540a2d561b490af7d558c); they are not
  verified on a live organization.

### Organization rulesets

- Organization rulesets are opt-in too: a config repo is opted in while
  `org/rulesets.yaml` exists (orgs only, schema `org-rulesets`). Without
  the file nothing changes: no plan reads org rulesets, and `export`,
  `export --check`, `export --check-unsupported` and `unsupported.txt` are
  as before (`org: org rulesets: <n> (not managed)` stays).
- The file maps a ruleset name to a `branch` or `tag` ruleset in the
  repository ruleset contract (without `update_allows_fetch_and_merge`)
  plus `repositories`: exactly one of `properties` (ordered `include` and
  `exclude` lists of `{name, values}` for properties
  `org/custom-properties.yaml` defines, sent in that order; `validate`
  checks names, duplicates and `allowed_values`) or `names` (patterns and
  `protected`). Once it exists, even as `{}`, it is authoritative over the
  rulesets github-yaml can manage: a live `branch` or `tag` org ruleset it
  does not list fails the org plan, and one removed from it is deleted on
  GitHub. Push rulesets, enterprise-level rulesets and a ruleset
  github-yaml cannot manage (selecting repositories by ID, by a system
  property or a property the YAML cannot hold, or by no repository
  condition; a `User` bypass actor; or a rule provider v6.13.0 cannot keep
  in state: merge queue, required deployments,
  `update_allows_fetch_and_merge`, or a rule type it has no field for) are
  never managed; export reports them in `unsupported.txt`, and a YAML name
  equal to one of theirs ignoring case fails the org plan. Rules the
  provider keeps but the contract has no key for (code scanning, Copilot
  review, required workflows, pattern and file rules) stay as GitHub has
  them, and export reports each. To opt in, create the file (`{}` is enough), then run
  `task accept-org`; a first `export --org` into a config repo without
  `org/org.yaml` (adoption) writes the file itself when the organization
  has a `branch` or `tag` ruleset.
- Case matters (verified against the GitHub REST API on 2026-12-05): a
  property condition must spell each property name exactly as
  `org/custom-properties.yaml` does (GitHub refuses another case with 422
  `Invalid property '<name>' with source 'custom'`; `validate` refuses it
  first), and org ruleset names are unique ignoring case (422 `Name must
  be unique`): two names that differ only in case fail the org plan, and
  so does a name that differs from a live one only in case (use the live
  spelling).
- An org ruleset deleted and re-created on GitHub under the same name fails
  the org plan with the `task refresh -- --org` hint, as a repository
  ruleset does.
- `--classify` treats org rulesets as repository rulesets
  (`ruleset-weakened`) and gains `ruleset-narrowed`: an active org
  ruleset whose repository selection may now leave out a repository it
  held (a value or pattern removed from `include`, one added to `exclude`,
  `protected` changed, the selector switched, a property condition added
  to or removed from `include`).
- **Permissions, only when opting in.** GitHub's permission data
  (github/docs@65078419f0c9041fbb2540a2d561b490af7d558c,
  `src/github-apps/data/fpt-2022-11-28/`) lists organization
  "Administration" **write** for every `/orgs/{org}/rulesets` endpoint,
  the GET ones included, so the read App or token that plans needs
  Administration write once the file exists, not only the write App
  ([docs/ci.md](ci.md#organizations)). Not verified on a live
  organization.

### Actions OIDC claims

- `org/org.yaml` takes a new optional key, `oidc`, with two optional
  lists, each opt-in on its own: `custom_properties` (the custom
  properties included in every Actions OIDC token of the org as
  `repo_property_<name>` claims) and `subject_claims` (the org's OIDC
  subject claim template). Without the key nothing changes: no plan or
  export reads the OIDC settings, the org plan saves no API diff, and
  `export`, `export --check`, `export --check-unsupported` and
  `unsupported.txt` are as before. A present key is authoritative:
  `custom_properties: []` removes every organization inclusion. An absent
  key is not managed, and removing a key changes nothing on GitHub:
  removing `subject_claims` forgets the template from state (planned in a
  stack root, never the provider's delete), and removing
  `custom_properties` leaves the live inclusions as they are.
- `custom_properties` is applied by the API step, which now runs for the
  org stack too (provider v6.13.0 has no resource for the inclusion list):
  the org plan saves the diff in `.plans/api/org.json`, the plan text, the
  summary (` api-changes=<n>`), `changes.txt` and the digest list each
  add or delete, and the step writes after the OpenTofu apply and reads
  the list back (a failure after the first write is exit 75). `apply-all`
  applies an org stack whose OpenTofu plan says `No changes.` but whose
  API step has changes. Every name must be defined in
  `org/custom-properties.yaml`, spelled as there (`validate`). An
  organization inclusion of a property defined at the enterprise level is
  never deleted, and export reports it as `org oidc custom property
  <name>: enterprise-level (not managed)`.
- `subject_claims` manages
  `github_actions_organization_oidc_subject_claim_customization_template`;
  a live template is imported. Removing the key forgets the template
  (`unsafe(forget)`); GitHub keeps it. A `repo_property_<name>` key must
  name a property `custom_properties` lists: properties included only at
  the enterprise level are not supported in `subject_claims` yet. Opted
  in, `export --org` keeps the committed `subject_claims` when GitHub has
  no template (the plan creates it).
- `--classify` gains `oidc-claims-changed`: a removal from the inclusion
  list, or any create, update or delete of the subject template (a create
  replaces GitHub's default `sub` for every repository). Adding an
  inclusion is safe.
- To opt in, add the key (`custom_properties: []` or the subject claims
  you want) and run `task accept-org`: it fills each opted-in key from
  GitHub. A first `export --org` into a config repo without `org/org.yaml`
  (adoption) writes a key itself when the organization has an inclusion or
  a custom subject template that plans no change.
- Verified against the GitHub REST API on 2026-12-05: inclusion names are
  matched case-insensitively, deleting a property definition leaves its
  inclusion in place (remove it from `oidc.custom_properties` in the same
  change; `validate` makes you), and the subject template endpoint answers
  404 when the org has none.
- **Permissions, only when opting in.** GitHub's permission data
  (github/docs@65078419f0c9041fbb2540a2d561b490af7d558c,
  `src/github-apps/data/fpt-2022-11-28/`) lists organization
  "Administration" read for reading both settings and Administration
  write for changing them, which the read and write Apps already have
  ([docs/ci.md](ci.md#organizations)). Not verified on a live
  organization.

## v0.4.3 to v0.5.0

v0.5.0 is a minor release ([docs/releases/v0.5.0.md](releases/v0.5.0.md)).
`go tool github-yaml upgrade` deletes `features.downloads`, which v0.5.0
removes ([Pages, Dependabot alerts and downloads](#pages-dependabot-alerts-and-downloads));
every other v0.4.3 file stays valid. Every change to the reusable
workflows' inputs and secrets is optional or a relaxation, so a v0.4.x
caller keeps working until `upgrade` rewrites it to the new pin.

A stack whose plan is refused because its repository is tainted (a create
that failed part-way) is recovered with `go tool github-yaml untaint --repo
R` ([planning](reference/planning.md#plan-classification-adopt-clean), "A
create that failed part-way"). `upgrade` does not add the
`untaint` task to an existing `Taskfile.yml`: copy it from a fresh `init`,
or run the line of the `forget` task with `untaint` in place of `forget`.

### Adopt and rotate in CI: organizations and public scope

1. **Rotate runs only from `main`.** For both kinds, `ghyaml-rotate.yml`
   now fails in preflight with `rotate runs only from a workflow_dispatch
   on main (got <event> on <ref>)` unless it was dispatched on `main`.
   Dispatch it with `gh workflow run rotate-state-key.yml --ref main`, or
   from the Actions tab with branch `main`.
2. **Organization config repository** (state mode git, `ci.runner` set,
   scope `private` or `all`). `upgrade` adds `.github/workflows/adopt.yml`
   and `.github/workflows/rotate-state-key.yml`. The existing secrets
   suffice: the read App pair and `GHYAML_BILLING_EMAIL` as repository
   secrets, the write App pair in environment `apply` (rotate's preflight
   fails when a write App secret is a repository or organization secret),
   and `GHYAML_STATE_KEY_NEXT` only during a rotation. For adopt to open
   its pull request, turn on "Allow GitHub Actions to create and approve
   pull requests" (Settings, Actions, General); without it the run prints
   a compare link. The pull request is opened by `github-actions[bot]`
   from an `adopt/` branch: an organization owner selects "Approve
   workflows to run" on it, after checking that its diff touches nothing
   but `repos/*.yaml` and `unsupported.txt` (docs/ci.md, "The adopt pull
   request").
3. **Public-scope user config repository.** `upgrade` adds
   `.github/workflows/adopt.yml`, which passes `GHYAML_STATE_REPO` (already
   set for plan-apply). The read PAT now pushes the unsupported baseline
   to the state repository (`export --no-push`, then `state push
   --baseline-only` after an adopt-clean plan), so add the state
   repository to the read PAT's selection with Contents read and write
   before the first adopt run; otherwise Push the baseline fails and
   nothing is adopted. A hand-written `adopt.yml` (or a hand-edited one) is
   not overwritten: `upgrade` writes `adopt.yml.new` beside it and exits 1;
   replace it with the render (`mv .github/workflows/adopt.yml.new
   .github/workflows/adopt.yml`) and run `upgrade` again.
4. **Output.** In a public-scope CI run `export` prints counts, never item
   text (`--log summary` is forced there; locally it stays full unless
   `--log summary`). `export --check-unsupported` reports a baseline line
   whose stack has no `repos/<r>.yaml` (an adoption pull request closed
   unmerged) as `orphaned`, exit 1; `task export -- --check-unsupported
   --update` drops it.

### Pages, Dependabot alerts and downloads

Provider 6.13.0 deprecates the `pages`, `vulnerability_alerts` and
`has_downloads` arguments of `github_repository`. v0.5.0 manages a site
with `github_repository_pages` and Dependabot alerts with
`github_repository_vulnerability_alerts`, and no longer manages downloads.

1. **What `upgrade` does.** `go tool github-yaml upgrade` deletes
   `features.downloads` from `defaults.yaml` and every `repos/*.yaml`, and
   deletes `features` too when that leaves it empty. A file without the
   key is left as it was, apart from its `$schema` header. Validate refuses
   the key afterwards:
   `features.downloads was removed in v0.5.0 (the provider deprecates has_downloads); delete it, or run github-yaml upgrade`.
2. **The first v0.5.0 plan shows imports only.** It imports
   `module.repository.github_repository_vulnerability_alerts.this[0]` for
   every repository that is not archived, and
   `module.repository.github_repository_pages.this[0]` where the YAML sets
   `pages` and the site exists. It shows no add, change or destroy, and
   `class=safe`. `github_repository` itself plans nothing: it ignores
   `pages` and `has_downloads`, so neither the site nor the downloads
   setting is touched.
3. **Two exceptions**, each because GitHub already differs from the YAML in
   a way v0.4 could not see:
   - an update of `enabled` on the alerts resource: the live alerts differ
     from `security.vulnerability_alerts`. v0.4 refreshed alerts only when
     GitHub returned `security_and_analysis`, which it leaves out for a
     private repository without Advanced Security. A plan that turns
     alerts off is `unsafe(alerts-disabled)`; one that turns them on is
     safe;
   - `1 to add` for `github_repository_pages`: the YAML sets `pages`, and
     the site is gone. The apply creates it again.

   Check before upgrading (read only, with a token that has Administration
   read, as `GHYAML_READ_TOKEN` does): GitHub answers 204 when a
   repository's alerts are on and 404 when they are off. Compare each
   answer with the repository's effective `security.vulnerability_alerts`
   (its file, else `defaults.yaml`). The script skips repositories that
   are archived on GitHub, whose alerts v0.5.0 does not manage, and stops
   with the error on any answer other than 204 or 404 (a missing
   permission, a wrong owner, a rate limit), so an error is never read as
   "off". Whether a missing permission can itself answer 404 has not been
   verified:

   ```sh
   (for f in repos/*.yaml; do r=$(basename "$f" .yaml)
     archived=$(gh api "repos/<owner>/$r" --jq .archived) || exit 1
     if [ "$archived" = true ]; then echo "$r archived, skipped"; continue; fi
     if err=$(gh api --silent "repos/<owner>/$r/vulnerability-alerts" 2>&1); then echo "$r on"
     else case $err in
       *"(HTTP 404)"*) echo "$r off" ;;
       *) echo "$r: $err" >&2; exit 1 ;;
     esac; fi
   done)
   ```

4. **Held imports.** If `repos/` manages the config repository, its state
   repository or a `repos.self` name, the imports of that repository are
   `unsafe(self)`. Under `ci.unsafe: hold` nothing applies until the owner
   dispatches `approve_digest` ([docs/ci.md](ci.md#gating)); a public
   config repository applies in `apply-review`. Until the imports are
   applied, the daily drift run fails, because `--require no-changes`
   counts imports, and it fails on every run, not once. Locally:
   `task plan-all`, read it, `task apply-all`, then `task verify`.
5. **Tokens.** A config that manages `pages` needs Pages: read on
   `GHYAML_READ_TOKEN` and Pages: read and write on `GHYAML_WRITE_TOKEN`
   (the Pages row of the README's token table); `github_repository_pages`
   reads `GET /repos/{owner}/{repo}/pages` on every plan. A config without
   `pages` needs nothing new. The organization Apps already have both
   ([docs/ci.md](ci.md#organizations)).
6. **Behaviour changes:**
   - archiving a repository forgets its alerts resource (`forget` in the
     plan, next to `archive`) and leaves alerts as they are. Validate warns
     on an archived repository file that sets
     `security.vulnerability_alerts`, and export no longer writes it for
     an archived repository;
   - archive a managed repository through the YAML (`archived: true`), not
     on GitHub first: once the state holds its alerts resource, a
     repository archived on GitHub cannot be planned (the provider's Read
     of that resource fails on an archived repository), and `plan` refuses
     it with the recovery: unarchive it on GitHub, set `archived: true`,
     plan and apply;
   - `pages: null` (or no `pages`) on a managed site forgets
     `github_repository_pages` and leaves the site. v0.4 disabled the site;
   - `pages.source_branch` needs `build_type: legacy`. Validate refuses it
     with a `workflow` build (`build_type` defaults to `workflow`):
     `pages.source_branch is only allowed when pages.build_type is legacy.`;
   - `rename` keeps Pages, alerts and Dependabot security updates in
     place: it rewrites the repository name these resources hold in state,
     so the next plan does not replace them. They are read by that name,
     so for a repository that holds any of them (every repository that is
     not archived) rename it on
     GitHub first: `rename` now checks that GitHub answers to the new name
     with the repository ID in state, and otherwise refuses and changes
     nothing. Letting the next plan rename the repository on GitHub still
     works for a state without any of them;
   - unarchiving a repository (or planning one archived on GitHub only)
     creates its alerts resource. A create with `enabled` not true is
     classified `alerts-disabled`, because it turns alerts off on GitHub;
     the create in a plan that also creates the repository stays safe;
   - new repositories are created with downloads off;
   - export no longer writes `features.downloads`.

## v0.4.2 to v0.4.3

v0.4.3 is a patch release ([docs/releases/v0.4.3.md](releases/v0.4.3.md)):
every v0.4.2 file stays valid, and `go tool
github-yaml upgrade` moves the pins and the `$schema` headers as usual. It
adds no CI failure, and an existing config still plans `No changes.`. Two
fixes avoid a 422 that was reported from the field and not verified here:

- `allow_forking: false` is no longer sent for a non-public repository of
  an organization whose `org/org.yaml` sets
  `settings.members_can_fork_private_repositories: false`; the org policy
  governs forking there, and an existing repository keeps the state's value.
  Repo stacks now read `org/org.yaml`, so in an organization config a change
  to it plans every repo stack as well as the org stack.
- A repository the plan creates, with `security.vulnerability_alerts` and
  `security.dependabot_security_updates` both false, gets no
  `github_repository_dependabot_security_updates`, and later plans leave it
  unmanaged while both stay false: the engine writes no import entry for it
  when the stack's state holds the repository but not the resource. The plan
  after the create is `No changes.`; no second apply is needed. Turning
  alerts or security updates on later creates it. A repository whose state
  holds it (every one applied before v0.4.3) keeps it, and adoption still
  imports it. Only the create path is covered: turning both off on an
  existing repository still sends the `DELETE` reported to fail with 422.
  `compat/v0.1.0` to `compat/v0.4.0` were regenerated for this, an
  owner-approved exception ([Proof before release](#proof-before-release)).

In git mode a `.state/` clone is now compared by its configured
`remote.origin.url`, so a `url.*.insteadOf` rewrite of the state server no
longer makes a run refuse its own clone.

`forget` refuses a state whose repository is tainted with no repository ID
(a create GitHub carried out, whose apply failed before the repository was
read back) with a message naming the risk. Only the name can be checked
there, and a token that cannot see a private repository also gets 404 for
it, so confirm the repository is gone before rerunning with
`--tainted-no-id`; the name must still be 404 or resolve to another owner,
and `--reason moved` refuses the flag.

## v0.4.1 to v0.4.2

v0.4.2 is a patch release ([docs/releases/v0.4.2.md](releases/v0.4.2.md)):
every v0.4.1 file stays valid, and `go tool
github-yaml upgrade` moves the pins and the `$schema` headers as usual. It
adds one CI failure. In a public config repository the preflight of
`github-as-code.yml` and `rotate-state-key.yml` now reads the environment
`apply-review` with `GHYAML_READ_TOKEN` and fails unless it has a required
reviewer: an unsafe plan and a state key rotation run there, and the
reviewer is the only review they get. A repository whose `apply-review`
already has a required reviewer sees no change. Otherwise every push,
pull request and dispatch (not a Dependabot run, and not the scheduled
drift run, whose event carries no repository visibility) fails in the
preflight with one of:

- `this repository is public and has no environment apply-review`: create
  it, deployable from `main` only, with the owner as required reviewer and
  the secret `GHYAML_WRITE_TOKEN`;
- `the environment apply-review has no required reviewer`: add the owner as
  its required reviewer (leave Prevent self-review off,
  [docs/ci.md](ci.md#gating));
- `cannot read the environment apply-review with GHYAML_READ_TOKEN`: the
  call failed for another reason, which the error carries; the read PAT
  needs Actions: read on this repository. GitHub gives every fine-grained
  token read access to public repositories, so a read PAT that does not
  select this repository should still read it; if this error names a
  refusal for such a PAT, add this repository to its selection.

Check before upgrading (read only):

```sh
gh api repos/<owner>/<repo>/environments/apply-review \
  --jq '[.protection_rules[]? | select(.type == "required_reviewers") | .reviewers[]?] | length'
```

A private or internal config repository, and an organization config
repository (always private or internal), make no new call.

Export words one line differently. On a repository without Advanced
Security, `unsupported.txt` now says
`community.code_scanning_default_setup: not available without Advanced Security (HTTP 403 Forbidden)`
instead of `not readable with this token (HTTP 403 Forbidden)`. Plan is
unaffected and still shows `No changes.`; a committed `unsupported.txt` with
the old line makes `export --check` report `differs: unsupported.txt` until
it is refreshed with `task export -- --check-unsupported --update` or a
re-export.

## v0.4.0 to v0.4.1

v0.4.1 is a patch release ([docs/releases/v0.4.1.md](releases/v0.4.1.md)):
every v0.4.0 file stays valid, and a user config repository's callers are
unchanged apart from the pins. An organization config repository with CI
moves from the numeric App IDs to the Apps' client IDs, because
`actions/create-github-app-token` v3 deprecates `app-id` in favour of
`client-id`:

1. For each App, copy its client ID (`Iv23…`) from Client ID on the App's
   settings page (organization settings, Developer settings, GitHub Apps,
   the App's Edit).
2. Create `GHYAML_READ_APP_CLIENT_ID` (the read App's client ID) as a
   repository secret, and `GHYAML_WRITE_APP_CLIENT_ID` (the write App's) as
   a secret of the environment `apply` only, next to the existing
   `GHYAML_*_APP_KEY` secrets.
3. Run `go tool github-yaml upgrade`: it moves the pins and rewrites
   `.github/workflows/github-as-code.yml` to pass the two client ID secrets
   instead of `GHYAML_READ_APP_ID` and `GHYAML_WRITE_APP_ID`. Merge it.
4. Delete the secrets `GHYAML_READ_APP_ID` and `GHYAML_WRITE_APP_ID`; no
   step reads them any more.

Until both client ID secrets exist, every run fails in Secrets present with
`GHYAML_READ_APP_CLIENT_ID is empty: set GHYAML_READ_APP_CLIENT_ID (the
App's client ID, Iv23…, …)` (and the same for the write App in the apply
job), before any token is minted. OpenTofu now gets the client ID as
`GITHUB_APP_ID` in CI; a local `op.env` may keep the numeric App ID in
`GITHUB_APP_ID`, since GitHub accepts either as the JWT issuer.

## v0.3.2 to v0.4.0

v0.4.0 adds CI for organization config repositories in state mode git
([docs/releases/v0.4.0.md](releases/v0.4.0.md)). Every v0.3.2 file stays
valid, and a user config repository's callers are unchanged apart from the
pins. To turn CI on for an organization config repository in state mode
git (scope `private` or `all`), set `ci.runner` in `github-yaml.yaml` and
run `go tool github-yaml upgrade`: it writes
`.github/workflows/github-as-code.yml` and takes over the
`.github/dependabot.yml` that `init` wrote. Create the Apps, the secrets and
the `apply` environment first ([docs/ci.md](ci.md#organizations)). An
organization in state mode s3 has no CI.

`ci.unsafe` is new and optional (default `hold`, the v0.3.2 behaviour). To
apply unsafe plans on merge, set `ci.unsafe: auto`, run `go tool
github-yaml upgrade` (it adds `unsafe: auto` to the caller) and merge both
files in one pull request; read
[docs/ci.md](ci.md#unsafe-plans-applied-on-merge-ciunsafe-auto) first.

`upgrade` does not rewrite `Taskfile.yml`. In an organization config
repository in state mode git written by an earlier `init`, every line that
runs `plan`, `plan-all`, `refresh`, `forget`, `apply`, `apply-all`, `rekey`,
`state push` or `rename` gives git no token, so it cannot clone or push a
private state branch. Give each of those lines the prefix a fresh `init
--kind org --state git` writes, in place of the one it has (`t=$(env -u
GITHUB_TOKEN gh auth token) && GH_TOKEN=$t env -u GITHUB_TOKEN` on the
`plan`, `plan-all`, `refresh` and `forget` lines, none on the others):
`t=$(env -u GITHUB_TOKEN gh auth token) && GITHUB_TOKEN=$t env -u GH_TOKEN`.
These are the lines, by task (`…` is `{{.CLI_ARGS}}`):

- `plan`: `plan`
- `plan-all`: `plan-all`
- `refresh`: `refresh`
- `forget`: `forget`
- `apply`: `apply`
- `apply-all`: `apply-all`
- `rekey`: `rekey`
- `state-push`: `state push`
- `rename`: `rename`
- `adopt`: `plan-all --require adopt-clean`
- `adopt-repo`: `plan --repo … --require adopt-clean` and `plan --org --require no-changes`
- `new-repo`: `plan --repo … --require creates-repo`
- `verify`: `plan-all --require no-changes`
- `accept`: `plan --repo … --require adopt-clean`
- `accept-org`: `plan --org --require adopt-clean`

The other lines keep their prefix. In scope `public` the `export` lines
also change (in `export`, `adopt`, `adopt-repo`, `verify`,
`adopt-roundtrip`, `accept` and `accept-org`): before `op run` they now
pass `GITHUB_TOKEN=$t env -u GH_TOKEN` instead of `GH_TOKEN=$t env -u
GITHUB_TOKEN`, so git clones the state repository with the `gh` token.
To see every line, compare `Taskfile.yml` with the one `go tool github-yaml
init --dir <scratch> --owner <org> --kind org --state git` (with your
`--visibility`) writes into an empty directory.

## v0.3.1 to v0.3.2

v0.3.2 is a patch release: every v0.3.1 file stays valid. It fixes the
first plan of a config repository in state mode s3, which failed for every
stack while no state existed yet ([docs/releases/v0.3.2.md](releases/v0.3.2.md)).
`go tool github-yaml upgrade` moves the pins and the `$schema` headers.

## v0.3.0 to v0.3.1

v0.3.1 is a patch release: every v0.3.0 file stays valid. `go tool
github-yaml upgrade` rewrites the `$schema` headers and the managed files as
usual. `upgrade` does not rewrite `README.md`, and the v0.3.0 one states a
wrong key-id rule, omits the passphrase ban, says `plan-all` prints the
digest, and omits that a public repository gets no state artifact: fix it by
hand as [docs/releases/v0.3.1.md](releases/v0.3.1.md) lists.

## v0.2.6 to v0.3.0

v0.3.0 is a minor release: the CI workflows move into the engine.

- **Upgrade:** `go get -tool github.com/TohaUA/github-yaml/cmd/github-yaml@v0.3.0`,
  then `go tool github-yaml upgrade`. For a user config repo in git mode it
  needs the network (it resolves the commit of the v0.3.0 tag through the Go
  proxy and `git ls-remote`; when that fails it exits 2 with the YAML
  files already migrated, and a second run finishes the job), and it:
  - adds `ci:` to `github-yaml.yaml` (`runner: ubuntu-latest`, `watch: []`);
  - replaces the v0.2.6 workflows with thin callers of the engine's reusable
    workflows, adds `adopt.yml` outside scope `public`, and rewrites
    `.github/dependabot.yml`;
  - writes `README.md.patch`: apply it (`git apply README.md.patch`), delete
    it, and commit the result with the rest.

  See [docs/ci.md](ci.md).
- **The runner.** Without a `ci.runner` of your own, `upgrade` takes it from
  the `runs-on` lines of the v0.2.6 workflows. They must all name the same
  single label, which becomes `ci.runner`. Otherwise (two different labels,
  a list, a block, an expression, `self-hosted`) `upgrade` lists every line,
  writes nothing and exits 2: make the lines agree, or set `ci.runner`. A
  `ci.runner` set in `github-yaml.yaml` before the upgrade wins over
  `runs-on`, and `upgrade` prints `note: ci.runner <r> in github-yaml.yaml
  is used; runs-on <v> of the v0.2.6 workflows (<files>) is not carried
  over` for each value it drops. With `repos.visibility: public` the runner,
  from either source, must be a GitHub-hosted label (`ubuntu-latest`,
  `ubuntu-NN.NN`, `ubuntu-NN.NN-arm`); any other is refused
  the same way (exit 2, nothing written): change every `runs-on` to such a
  label, or set `ci.runner` to one.
- **A hand-edited workflow.** `upgrade` replaces a v0.2.6 workflow that
  differs from the v0.2.6 render only in `runs-on` values and in the commit
  and tag of step pins, and a `.github/dependabot.yml` that is byte-identical
  to the v0.2.6 one. Any other edit is a conflict: `upgrade` leaves the file, writes the new
  render as `<file>.new`, prints `conflict: <file>: hand-edited; wrote
  <file>.new` and exits 1 after writing every other file. A caller cannot
  keep a hand edit, so:

  ```sh
  # a caller holds no steps: put the runner into ci.runner in github-yaml.yaml; any other edit is dropped
  mv .github/workflows/github-as-code.yml.new .github/workflows/github-as-code.yml
  go tool github-yaml upgrade            # exit 0; re-renders the callers when ci: changed
  ```

  Running `upgrade` again without replacing the file gives the same
  conflict, and so does copying the new content in while keeping the edit:
  the file's header records the hash of the render.
- **Dependabot:** the rendered `.github/dependabot.yml` keeps `gomod` only
  (the engine ref is the callers' only action, and it moves with `upgrade`).
  A Dependabot `gomod` bump of the engine alone fails CI's engine-version
  check until `go tool github-yaml upgrade` is run on that branch.
- **Unsafe applies in a private repository:** the `apply_unsafe` dispatch is
  gone. A held plan prints its digest; apply it with `gh workflow run
  github-as-code.yml --ref main -f approve_digest=<hex>`.
- **v0.3.0 refuses three things that v0.2.x only warned about.** Run `go tool
  github-yaml validate` before `upgrade` to see them:
  - `repos.visibility: public` with a state mode other than git is refused
    at load: a public config repo needs `state.mode: git`, with its state in
    a separate private repository.
  - `community.private_vulnerability_reporting` on a repository whose
    effective visibility is not public is an error: remove the key, or set
    it to `null` there to opt out of `defaults.yaml`.
  - a plain `fork.sync: off` is an error (YAML 1.1 reads it as a boolean):
    quote it as `sync: "off"`.
- **New commands:** `adopt-check`, `watch-workflows`, `plan-all --only`,
  `validate --ci-scope`. `plan-all` also writes `.plans/changes.txt` and
  ends `summary.txt` with `# digest: sha256:<hex>`.

## v0.2.5 to v0.2.6

v0.2.6 is a patch release: every v0.2.5 file stays valid.

GitHub's "Get a repository" returns a repository's merge settings
(`allow_squash_merge`, `allow_merge_commit`, `allow_rebase_merge`,
`allow_auto_merge`, `allow_update_branch`, `delete_branch_on_merge`, the
merge and squash commit title and message, and
`use_squash_pr_title_as_default`) only to a token with Contents read and
write (<https://docs.github.com/en/rest/repos/repos#get-a-repository>). A
plan token with Contents read only reads them as unset, so every
non-archived repository planned an update of
`module.repository.github_repository.this` although GitHub matched the
state: the CI plan showed changes and the daily drift run failed. An apply
re-sent the values GitHub already had, which is harmless.

- Preflight now reads each repo stack's live repository in every scope (one
  `GET /repos/{owner}/{repo}`, before only in scope `public` or `private`)
  and fails a live, non-archived repository that comes back without
  `allow_squash_merge`: `preflight: repo <r>: the token cannot see merge
  settings (GitHub shows them only to a token that can push: Contents read
  and write, and the repository in its selection); give the plan token
  Contents: read and write and make sure it covers this repository`. A
  repository outside a fine-grained PAT's selection fails the same way, since
  GitHub then shows it read-only. Archived repositories and
  repositories GitHub does not have yet pass.
- Give the read PAT (`GHYAML_READ_TOKEN`) the repository permission
  Contents: **Read and write** (owner go): on GitHub, Settings, Developer
  settings, Fine-grained tokens, edit the token and change only Contents.
  The selection, expiry and other permissions stay; the token value does
  not change, so the Actions secret and 1Password stay as they are. The
  write PAT already has it. For an organization, the GitHub App (and a
  fine-grained `gh` token used for preflight) needs Contents: read and write
  as well.
- `upgrade` does not rewrite `README.md`; edit it by hand and compare with a
  fresh `init`. In a user config repo with CI, in "PAT rotation":
  - in the **read** bullet, replace `Read-only permissions.` with

    ```markdown
    Read permissions, except Contents: read
      and write, which GitHub requires to show merge settings.
    ```

  - replace the Contents row of the permission table with

    ```markdown
    | Contents | read and write (GitHub shows merge settings only to contents:write) | read and write | merge settings, the state branch (the write PAT pushes it), `.github/dependabot.yml` |
    ```

  - append to the paragraph that starts `A missing permission fails a call
    with 403`:

    ```markdown
    Contents
    write is the exception: without it GitHub answers 200 but leaves out the
    merge settings, so the plan would update every repository; the preflight
    fails instead with `the token cannot see merge settings`.
    ```

  In an organization config repo, insert after the sentence
  ``OpenTofu itself authenticates only as the organization's GitHub App from
  `op.env`.`` (in the introduction, before `Each prompting task plays a
  sound`):

  ```markdown
  GitHub shows a repository's merge
  settings only to a token with Contents read and write, so the App needs the
  repository permission Contents: read and write (a fine-grained `gh` token
  too; a classic one with `repo` sees them); without it every plan updates
  every repository's merge settings.
  ```

- `upgrade` does not rewrite workflows; in a user config repo with CI, in
  the header of `.github/workflows/github-as-code.yml`, replace the line
  `#   GHYAML_READ_TOKEN   read-only fine-grained PAT (plan, drift, preflight)`
  with

  ```yaml
  #   GHYAML_READ_TOKEN   read PAT (plan, drift, preflight): read permissions,
  #                       except Contents read and write (merge settings)
  ```

## v0.2.4 to v0.2.5

v0.2.5 is a patch release. The state key id (before the first `:` of
`GITHUB_YAML_STATE_KEY`) must now start with a lower-case letter:
`^[a-z][a-z0-9-]{0,31}$`. The id names a key provider and a method in
`TF_ENCRYPTION`, and OpenTofu reads it as an identifier, so an id that
started with a digit or `-` (for example `2026-11`) passed the engine's check
and then failed every OpenTofu run with "A single static variable reference
is required". No state can have been written with such an id. Prefix the id
with a letter (for example `k2026-11`) in the key and in every copy of it
(1Password, `GHYAML_STATE_KEY`).

Adopting a private repository on a plan without Advanced Security failed
`--require adopt-clean` with `not state-only:
module.repository.github_repository.this.vulnerability_alerts`: GitHub leaves
`security_and_analysis` out of such a repository, provider 6.13.0 then never
reads the setting, and the import leaves it null while the YAML holds the
value export read. Such an unread value on import is now state-only (the
apply sends the same value). Nothing to edit.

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

- `validate` refuses plain (unquoted) scalars, keys and values, that
  OpenTofu's YAML 1.1 decoder reads differently from the YAML 1.2 rules
  `validate` checks with: `yes`/`no`/`on`/`off`/`y`/`n` in any case,
  timestamps such as `2024-01-01`, numbers with a leading `0` (`017`) or an
  underscore (`1_000`), `0b101`, integers OpenTofu reads as strings
  (`0X1F`, `+0x1F`, `0B1`, `0O17`, `+0o17`: write them in decimal), and as
  keys `null`, `~`, `True`/`FALSE`
  (any case but `true`/`false`) and numbers other than plain integers
  (`1.0`, `+12`). The error names `file:path` and says
  "quote it": quote such values (`description: "yes"`). This can fail a
  hand-written file v0.2.3 accepted, although a patch release keeps
  existing YAML valid: such a file was already planned wrongly
  (`description: yes` planned `"true"`, a label key `no:` planned a label
  `false` and deleted the live `no` label), so refusing it is the fix. The
  one exception was `fork.sync: off`, which plans nothing yet: a warning
  in v0.2.x, an error since v0.3.0. Files written by `export` are already
  quoted, except a label named `<<`, which `export` before v0.2.4 wrote
  plain (OpenTofu reads it as a merge key): quote it by hand.
- `validate` refuses `archived: true`, `fork` and `template` in
  `defaults.yaml` (`archived: false` and `null` pass). The engine reads
  `archived` from the repo file only, so a defaults `archived: true`
  archived every repository while `defaults.yaml` still applied; a defaults
  `fork` or `template` made every new repository a copy of one source. Move
  such keys to `repos/<repo>.yaml`.
- `validate` checks the repository module's cross-field rules on the
  effective config (`defaults.yaml` layered under the repo file), so a file
  that passes `validate` no longer fails at plan: `rulesets.*.rules.required_checks`
  without `checks`, `actions.selected` while the effective `actions.allowed`
  is not `selected`, `pages.build_type: legacy` without `source_branch`,
  `access.teams` for a user owner, an environment with `branch_policy: custom`
  and no `environment_branch_patterns` entry, and an
  `environment_branch_patterns` entry for an environment that is missing or
  not `custom`. Each failed every plan before, so no working config changes.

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

- The scaffolded `github-as-code.yml` plan job could report `class=safe` or
  `changes=false` for a summary larger than a pipe buffer (about 64 KB):
  `grep -q` stopped at its first match, `printf` got SIGPIPE, and `pipefail`
  failed the `if`. `upgrade` does not rewrite workflows; in
  `.github/workflows/github-as-code.yml`, step `Plan`, replace

  ```sh
  changes=false
  if printf '%s\n' "$body" | grep -Ev '^[^ ]+: No changes\.( live-not-in-yaml=[0-9]+)?( class=[^ ]+)?$' | grep -q .; then
    changes=true
  fi
  class=safe
  if printf '%s\n' "$body" | grep -q 'class=unsafe'; then class=unsafe; fi
  ```

  with

  ```sh
  changes=false
  n=$(printf '%s\n' "$body" | { grep -Ev '^[^ ]+: No changes\.( live-not-in-yaml=[0-9]+)?( class=[^ ]+)?$' || true; } | { grep -c . || true; })
  if [ "$n" -gt 0 ]; then changes=true; fi
  class=safe
  n=$(printf '%s\n' "$body" | { grep -c 'class=unsafe' || true; })
  if [ "$n" -gt 0 ]; then class=unsafe; fi
  ```
- In scope `public`, the scaffolded `github-as-code.yml` apply job uploaded
  the encrypted state as the artifact `encrypted-state` when `state push`
  failed, and the public repository's artifacts are public. It now uploads
  nothing and points to the runbook. Scopes `private` and `all` are
  unchanged. `upgrade` does not rewrite workflows; in a scope `public` config
  repo, in `.github/workflows/github-as-code.yml`, replace the step

  ```yaml
      # Encrypted state files only; nothing plaintext is ever uploaded.
      - name: Keep the unpushed state
        if: always() && steps.push.outcome == 'failure'
        uses: actions/upload-artifact@<sha> # <version>
        with:
          name: encrypted-state
          path: .state/**/*.tfstate
          include-hidden-files: true
          retention-days: 7
  ```

  with

  ```yaml
      - name: Keep the unpushed state
        if: always() && steps.push.outcome == 'failure'
        run: echo "::error::state not pushed and not uploaded (public repository); follow README \"After exit 75\", entry state not pushed"
  ```

  and delete any `encrypted-state` artifact the repository already has
  (`gh api repos/<owner>/<repo>/actions/artifacts --jq '.artifacts[] | select(.name=="encrypted-state") | .id'`,
  then `gh api -X DELETE repos/<owner>/<repo>/actions/artifacts/<id>`). The
  new "After exit 75" text for `README.md` is in a fresh `init --visibility
  public` render.
- `--classify` marks a rename of the config repository or the state
  repository (or of a `repos.self` repository) `class=unsafe(self)`; it was
  `class=safe`, because only the new name was compared. No file changes.
- `plan-all --require <gate>` exits 1 whenever a gate fails. When other
  stacks also failed it dropped the gate failure, and exited 75 when those
  failures were all temporary (a state lock), so CI read a failed gate as
  "retry later". No file changes.
- `apply-all` reads every line of `.plans/summary.txt`. A line over 64 KiB
  (a long error) stopped its reading silently, so an `error:` line after it
  was missed and the stacks before it were applied. No file changes.
- With `--log summary` (CI), a validate failure before `plan`, `plan-all`
  or `refresh` printed only `validate failed; nothing planned:`. It now
  prints `validate failed; nothing planned: <n> problems: <file>:<path>, …`,
  still without the messages (they can quote a YAML value); run `validate`
  locally for them. No file changes.
- `--classify` marks more loosening changes unsafe, so some plans that were
  `class=safe` are now `class=unsafe(<reasons>)` and need review: new
  reasons `protection-weakened` (a classic branch protection loosened in
  place) and `permission-raised` (an organization admin, a team maintainer,
  or a collaborator or team at `maintain`, `admin` or a custom role, new or
  raised), and `ruleset-weakened` now also covers an active ruleset whose
  rules loosen, whose conditions narrow or whose bypass list grows. Anything
  that reads the reason tokens should accept the two new ones. The
  scaffolded `README.md` lists them in its "CI" section; copy that sentence
  from a fresh `init` render if wanted. No other file changes.

v0.2.4 is a patch release: every v0.2.3 file stays valid. Several settings
that are not modeled (export lists them in `unsupported.txt`) were not
ignored by the modules either, so a plan reverted them on GitHub. A plan
that showed such an update shows `No changes.` after the upgrade.

- Environment required reviewers, `prevent_self_review` and
  `can_admins_bypass` are in `ignore_changes`; GitHub's values stay (until
  v0.2.4: reviewers removed, `can_admins_bypass` back to `true`).
- Classic branch protection `require_conversation_resolution`,
  `lock_branch`, `force_push_bypassers`, `restrict_pushes`, review
  dismissal restrictions and pull request bypassers are in
  `ignore_changes`; GitHub's values stay (until v0.2.4: a locked branch was
  unlocked, push restrictions and bypassers removed).
- Ruleset rules the contract has no keys for (merge queue, patterns, file
  restrictions, Copilot review, required deployments, required code
  scanning), `pull_request` required reviewers and `required_status_checks`
  `do_not_enforce_on_create` are in `ignore_changes`; GitHub's values stay
  (until v0.2.4: removed from the ruleset).
- Export no longer writes a ruleset whose `required_status_checks` rule has
  no checks; it reports it with `not exported`, and it is not imported, so
  the plan does not count it in `live-not-in-yaml`. Until v0.2.4 export wrote
  the ruleset without that rule, and the plan deleted the rule. A ruleset
  that a v0.2.3 export wrote so still plans the rule away: before applying,
  add the checks it should require under `rules.required_checks`.
- org.yaml `actions.enabled_repositories` accepts `selected`; its repository
  list is not modeled and stays as GitHub has it. Until v0.2.4 export left
  the key out for a live `selected` and the default `all` applied over it.
  If a v0.2.3 export wrote such an org.yaml, set
  `enabled_repositories: selected` before applying. Switching to `selected`
  from YAML is refused at plan time (the provider would set `selected` on
  GitHub, then fail without a repository list): set it in GitHub, then
  re-export.
- With `actions.enabled_repositories: none` the org module no longer sends
  `allowed_actions`; until v0.2.4 every plan showed `allowed_actions` going
  from `""` to `"all"`. Switching an org to enabled_repositories none sends
  an empty allowed_actions; not yet checked against the live API.
- Org export fails when GitHub does not return a setting whose provider
  default is `true` or `read` (`has_*_projects`,
  `default_repository_permission`, `members_can_create_*` except internal
  repositories), usually because the token is not an org owner's. Until
  v0.2.4 it left the key out and the plan applied the default over the live
  value. If an org.yaml from a v0.2.3 export lacks such a key and
  `unsupported.txt` lists it as `not returned for this token`, export
  again with an owner's token.
- `plan` fails for an org stack when a member login, team slug or runner
  group name in the YAML changed in case alone. The module keys them by the
  YAML spelling, so until v0.2.4 such a plan revoked the membership or
  deleted the team or runner group and created it again. Keep the spelling
  the state has; state addresses are unchanged.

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
that cannot fully work now warn in `validate`; since v0.3.0 they are errors.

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

Revert the upgrade commit with git. Re-pinning `go.mod` alone is not a
rollback: `upgrade` also rewrote the `$schema` header of every YAML file
and, since v0.3.0, `github-yaml.yaml` (`ci:`) and the managed files (the
callers, pinned to the newer release's commit, and
`.github/dependabot.yml`). With only `go.mod` moved back, every CI job
fails its engine-version check (`engine workflow <new> ≠ go.mod <old>`), and
the older engine's `upgrade` does not go down: `migrate: config is for
<new>, newer than the running engine <old>; downgrades are not supported`.

```sh
git revert <upgrade commit>      # -m 1 for a merge commit
task validate
task verify
```

The revert restores `go.mod`, `go.sum`, the headers, `github-yaml.yaml`,
`.github/` and `README.md` as one change; for v0.3.0 it also deletes
`adopt.yml` and brings back the v0.2.6 workflows. An upgrade that is not
committed yet is undone with `git restore .` and by deleting the untracked
files `upgrade` wrote (`git status --short` lists them: a new `adopt.yml`,
`README.md.patch`, any `<file>.new`).

What a revert does not roll back:

- Anything applied with the newer release. The changes stay on GitHub, and
  the state stays as the newer release wrote it. A release may ship a
  provider that upgrades the state format, or `moved` blocks that change
  state addresses; its upgrade notes say so, and after an apply with such a
  release the older engine may no longer read the state. v0.3.0 is not one:
  its OpenTofu roots, provider lock and `.opentofu-version` are those of
  v0.2.6.
- Files committed after the upgrade (a repository adopted since) keep the
  newer `$schema` header. Set it to the older version by hand: `validate`
  warns about a header that differs from the running engine, and a later
  `upgrade` stops on headers that disagree.

## Developing the engine against a real config

Use an untracked `go.work`, or an uncommitted
`replace github.com/TohaUA/github-yaml => ../github-yaml` in the config repo.
Nothing private enters the engine.

## Missing capability

Add it to the engine as a generic option. Config repos never get their own
`.tf` files.
