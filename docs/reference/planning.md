# Planning and applying

What a plan checks, resolves and refuses, and how `apply-all` uses it.

## plan-all and apply-all

`plan-all` plans every repo stack (`--jobs N` at a time, default 4, minimum
1), then the org stack,
and writes `.plans/summary.txt`: one `<stack>: <summary line>` or
`<stack>: error: …` line per stack it attempted. A single `plan --repo R` /
`plan --org` rewrites that stack's line (appending it when plan-all did not
list the stack; with no summary yet it writes none) and drops the `# digest`
line, since the digest no longer describes the whole tree. A failed plan,
at any
step, leaves no plan file.

`apply-all` takes the stacks the summary lists, refuses when one line is an
error or one of those stacks has no saved plan, and then decides from each
plan file itself: it runs `tofu show` on every `.tfplan` with that
stack's environment and applies, one at a time, those that are not
`No changes.` (an outputs-only plan is applied), the org stack first, then
the repo stacks: repo stacks reference the teams, settings and Actions policy
the org stack manages. It stops at the first failure, so a
failed org apply applies no repo. A plan whose `tofu show` said `No changes.` at plan time
leaves `<plan>.tfplan.nochanges`, the plan file's SHA-256; `apply-all`
skips that stack without `tofu init` or `tofu show` while the plan file
still has that hash, so applying one stack of many does not open the
others.

**State locking** is off unless `backend.lock: true` is set in
`github-yaml.yaml`; then `init` passes `-backend-config=use_lockfile=true`.
Turn it on only once locking is proven on the state store (it is not yet, see
[Status](../../README.md#status)); until then, run one operator at a time. See
[Limits](limits.md).

## Preflight

`plan`, `plan-all` and `refresh` validate the tree, then make read-only GitHub calls with
`GH_TOKEN` or `GITHUB_TOKEN` (and `GITHUB_API_URL`) from the environment, before
any OpenTofu call:

- org stack: warns when `members.yaml` adds members beyond the org's
  `plan.filled_seats` of `plan.seats` (a paid seat). A live member, team or
  runner group that YAML does not list fails the org plan after OpenTofu
  planned it, unless the plan deletes it (it is still in state, so removing
  it from YAML removes it on GitHub). A plan that would switch org Actions
  (`actions.enabled_repositories`) to `selected`, or change them while they
  are on `selected` with no repositories, also fails the org plan:
  switching org Actions to selected repositories is not supported from
  YAML; set it in GitHub, then re-export (an org already on `selected` with
  repositories plans as usual).
- repo stack: fails when the effective visibility is `public` and either the
  effective `runner_group` is set or the repository has self-hosted runners.
  Effective = repo file key (an explicit `null` opts out), else
  `defaults.yaml` (ignored for archived repos), else `private` / none.
- repo stack: one `GET /repos/{owner}/{repo}` (a 404 is a create and
  passes). In scope `public` or `private`, it fails when the live visibility
  is outside the scope. In every scope, it fails when a live, non-archived
  repository comes back without its merge settings (`allow_squash_merge`
  absent or null): GitHub shows them only to a token that can push
  (Contents read and write, and the repository in a fine-grained PAT's
  selection), and a plan without them reads every merge setting as unset
  and plans an update of each repository. The error is `preflight: repo <r>:
  the token cannot see merge settings (GitHub shows them only to a token
  that can push: Contents read and write, and the repository in its
  selection); give the plan token Contents: read and write and make sure it
  covers this repository`. The org
  stack has no merge settings and is not checked.
- prints `github-yaml: info: token expires: <YYYY-MM-DD>` (or
  `github-yaml: info: token expiry: not reported`) and warns when the token expires within 30 days.

For an organization, preflight reads GitHub with the operator's own token,
since the CLI does not mint a GitHub App token (future work). Export it before
running, e.g. `GH_TOKEN=$(env -u GITHUB_TOKEN gh auth token)`; it needs
`read:org`. Exporting an organization's repositories also reads its runner
groups, which needs `admin:org` on a classic PAT or OAuth token (as `gh auth
login` issues), or the organization "Self-hosted runners" read permission on
a fine-grained token or GitHub App. A config repo that has opted in to
custom properties (`org/custom-properties.yaml` exists) also needs the
organization "Custom properties" read permission on a fine-grained token or
GitHub App, for the definitions (GitHub's permission data,
github/docs@65078419f0c9041fbb2540a2d561b490af7d558c); which classic scope
covers it is not verified. A repository's values need only Metadata read.
Opted in, a plan fails when the token cannot read the definitions; an
`export --org` reports them as unreadable and writes no
`org/custom-properties.yaml`. A repository export fails when it cannot read
the repository's values (repository "Custom properties" read or Metadata
read) or the definitions (organization "Custom properties" read), naming
the repository and the permission: an export without the values would make
the next plan clear every live value.
Without the file nothing asks for them (an `export --org` counts them, as
it always has). A config repo that has opted in to org rulesets
(`org/rulesets.yaml` exists) also needs the organization "Administration"
permission on a fine-grained token or GitHub App: GitHub's permission data
(github/docs@65078419f0c9041fbb2540a2d561b490af7d558c,
`src/github-apps/data/fpt-2022-11-28/`) lists Administration write for every
`/orgs/{org}/rulesets` endpoint, the GET ones included; not verified live.
Without the file nothing asks for them. A config repo that has opted in to
an `org/org.yaml` `oidc` key also needs the organization "Administration"
permission: GitHub's permission data
(github/docs@65078419f0c9041fbb2540a2d561b490af7d558c,
`src/github-apps/data/fpt-2022-11-28/`) lists Administration read for `GET
/orgs/{org}/actions/oidc/customization/properties/repo` and `GET
…/customization/sub`, and Administration write for the `POST`, `DELETE`
and `PUT` that change them; a classic token needs `read:org` to read and
`admin:org` (the inclusion list) or `write:org` (the subject template) to
write, per GitHub's REST description. Not verified live. Without the key
nothing asks for them. The scaffolded Taskfile always passes the operator's gh token to
`export`, `unmanaged` and `new`, and for an organization also to `plan`,
`plan-all`, `refresh`, `forget` and `untaint`; for an organization in state
mode git it passes it as `GITHUB_TOKEN` (and removes `GH_TOKEN`) to those five
and to `apply`, `apply-all`, `rekey`, `state push` and `rename`, because git
clones and pushes the state branch with `GITHUB_TOKEN` and the organization's
`op.env` holds only the App. A user's `plan`, `plan-all`, `refresh`, `forget`
and `untaint` keep the token from `op.env`, so the expiry warning checks the
token OpenTofu uses. For an organization the merge-settings check therefore
reads with the operator's token (a classic token with `repo` sees merge
settings; a fine-grained one needs Contents read and write), not the App:
the organization's GitHub App, and any read-only App a future organization
CI plans with, needs the repository permission Contents: read and write
too, or its plans read every merge setting as unset. In CI, an
organization config repository in state mode git with `ci.runner` set plans
and applies with two GitHub Apps whose installation tokens the workflow
mints; each token is also the `GITHUB_TOKEN` git uses on the state branch
(see [docs/ci.md](../ci.md#organizations)). For a user outside `repos.visibility: public`,
`unmanaged` and a full or `--missing` export list the token holder's own
repositories (`/user/repos`), so they refuse (exit 2) a token whose `GET
/user` login is not `owner`. The CLI strips `GH_TOKEN` and `GITHUB_TOKEN` from every `tofu`
child of an organization, so OpenTofu still authenticates only as the App.

## Import resolution

Import IDs are generated by code at plan time, the same way on every run; no
operator writes or commits an import file. Before `tofu init`, every `plan`,
`plan-all` job and `refresh` resolves the stack's import map from live
GitHub (`internal/imports`, the endpoint walk `export` also uses, with the
same skip rules) on the invocation's one client, so every job shares its
waits and retry budget. The map is written to the git-ignored
`.plans/imports/repos/<repo>.json` or `.plans/imports/org.json` and passed as
`-var imports_file=<path>`; `plan-all` never deletes `.plans/imports/`,
because a saved plan reads its imports file again at apply. The roots import
only what the YAML declares and list every other live object of a keyed
section in `output "unmanaged"` (`<section>[<key>]`, sorted).

- A failed resolution (an API error, a spent retry budget) fails the stack
  as `<stack>: imports: …` and starts no OpenTofu call for it; the other
  stacks are planned. Only a definite 404 for the repository gives an empty
  map (the repository is then created).
- A repository whose live owner or name differs from the file name (a
  rename or transfer that GitHub answers with a redirect, or a case-only
  difference) fails with `imports: <owner>/<repo> resolves to <full_name>; …`.
- A ruleset, deploy key, environment or custom property value whose YAML
  key matches a live key only when case is ignored fails with `imports:
  <section> '<yaml>' differs only in case from live '<live>'; use the live
  spelling`, and so does an `org/custom-properties.yaml` name that matches
  a live definition only when case is ignored (org plan). Variable names
  must be uppercase (schema). Org members, teams and runner groups are
  imported case-insensitively and re-keyed to the YAML spelling. GitHub
  matches custom property names case-insensitively too (verified against
  the GitHub REST API on 2026-12-05: a definition read or a repository value
  written under another case reaches the existing property), but the
  provider (integrations/github v6.13.0) reads a repository's value back by
  the exact name, so a re-cased name would plan the value again on every
  run: spell every property name as GitHub has it (export does). A
  repository file must spell a name as `org/custom-properties.yaml` does
  (`validate`); two names in that file that differ only in case fail the
  org plan, and so does a key re-cased against the state.
- A ruleset (an org ruleset too) or deploy key whose state ID differs from
  its live ID (deleted and re-created on GitHub) fails with `<section>[<key>] was recreated on
  GitHub (state <old>, live <new>); run: task refresh -- <stack flag>, then
  (owner go) task apply -- <stack flag>`. `refresh` plans
  `tofu plan -refresh-only` into the stack's plan file and prints
  `Refresh-only: <n> changed outside OpenTofu`; applying it drops the stale
  instance from state (never `state rm`), and the next plan imports the live
  ID. A re-created classic branch protection is not detected this way (its
  state holds a node ID); it plans a create.

## Plan classification (`adopt-clean`)

Full reference, with every reason and `--require` gate: [docs/reference/plan-output.md](plan-output.md).

`plan` prints the summary line and either `adopt-clean` or the paths that are
not state-only, from `tofu show -json`:

- imports (no-op or update) and data reads are fine;
- a create, delete, replace or forget of any resource is reported as
  `<address> (create)` and so on;
- an update reports each top-level attribute whose value changes (unknown
  after apply counts as a change) as `<address>.<attr>`, unless it is
  state-only: `archive_on_destroy`, `ignore_vulnerability_alerts_during_read`
  and `downgrade_on_destroy` on any resource, plus, on
  `module.repository.github_repository.this` only when `archived` is true
  before and after, the nine merge attributes the provider plans but never
  sends for an archived repository (`allow_merge_commit`,
  `allow_squash_merge`, `allow_rebase_merge`, `allow_auto_merge`,
  `delete_branch_on_merge`, `squash_merge_commit_title`,
  `squash_merge_commit_message`, `merge_commit_title`, `merge_commit_message`),
  and `vulnerability_alerts` on that resource when an import left it null:
  provider 6.13.0 reads it only when the repository response has
  `security_and_analysis`, which GitHub leaves out for a private repository
  without Advanced Security, so the plan sets the value export read from
  `GET .../vulnerability-alerts` (the apply sends that same value);
- `terraform_data.schema` and `terraform_data.guard` are ignored.

A visibility change of an existing repository is printed as a warning
(`warning: visibility of <owner>/<repo> changes from <a> to <b>`); with
`--log summary`, which names no repository there, as
`warning: visibility-change (<n> stack(s))`.
A repo stack whose state holds a managed resource fails as `vanished: …`
when the plan creates `github_repository.this`; its plan file is removed.
That planned create is the only signal: a failed `tofu plan` is always
reported as a plan error, whatever it says (provider 6.13.0's
`data.github_repository` returns null attributes, not a 404 error, for a
missing repository). Any failure after `tofu plan` (show, JSON parsing,
the guard) removes the plan file too, so `apply` refuses. A missing state, a
state with no resources (as `forget` leaves it) and one with only data
sources count as empty. Every stack error, `vanished` included, carries the
full OpenTofu output of that stack.

A plan that deletes or replaces a `github_repository` fails its stack, in
every stack and whatever `--classify` or `ci.unsafe` say, and its plan file
is removed, so neither `apply` nor CI can apply it. With
`archive_on_destroy = true` a replace would archive the existing repository
and then fail to create one under the same name; a plain delete would
archive it. The error names the repository and why the plan replaces it:
the attributes in the plan's `replace_paths` (provider 6.13.0 forces a new
repository when `fork`, `source_owner` or `source_repo` change; the module
lists them in `ignore_changes`, so a YAML edit alone does not plan that),
a tainted instance,
or the plan's `action_reason`. Change the YAML back; to retire a
repository set `archived: true`. Re-creating or deleting a repository is a
manual owner action outside github-yaml. A replace is checked before the
`vanished` check, so it is never reported as a vanished repository. The
repo root always declares `github_repository.this`, so a plain delete
means a stale engine tree or a bug.

**A create that failed part-way.** GitHub can create a repository and the
same apply then fail. With a fine-grained PAT limited to selected
repositories this is what happens: GitHub does not add a repository the
token creates to that token's selection, so the provider's next writes to
it fail, and the state keeps `github_repository.this` tainted, usually
without a repository ID. The next plan would replace it and is refused, as
above. Add the repository to the selection of every fine-grained PAT that
reads or writes it (in CI, `GHYAML_READ_TOKEN` and `GHYAML_WRITE_TOKEN`),
then run `untaint --repo R` (`task untaint -- --repo R`). It checks that
`GET /repos/<owner>/R` answers 200 under this owner by that name and, when
the state holds a repository ID, with that ID; any other answer, a 404
included (a token that cannot see a private repository gets 404 too), is
refused and nothing is changed. It then runs `tofu untaint
module.repository.github_repository.this` on the stack's state, and
nothing else. The state is written as every state write is (encrypted with
`GITHUB_YAML_STATE_KEY` when it is set, never with
`GITHUB_YAML_STATE_KEY_NEXT`), and in state mode git it is committed and
pushed like a `rename`. The next plan
refreshes the repository instead of replacing it. If GitHub does not have
the repository, retire the state with `forget --reason other
--tainted-no-id` instead (see [State moves](state.md#state-moves)).

**A repository archived on GitHub first.** Archive a managed repository
by setting `archived: true` in its YAML: the apply archives it and forgets
its Dependabot alerts and security updates resources in one step (GitHub
turns security updates off on archive; neither setting is managed on an
archived repository, and `validate` warns when its YAML sets one). Secret
scanning and push protection are not managed on an archived repository either
(GitHub turns push protection off on archive), so `security.secret_scanning*`
plans no change there and `validate` warns when the YAML sets them. Archived on GitHub while the
stack's state still holds that resource, the repository cannot be planned:
the provider's Read of the resource fails on an archived repository. `plan`
refuses such a stack before OpenTofu runs (`<owner>/R is archived on
GitHub, but the state still holds its Dependabot alerts resource, ...;
nothing was planned`). Unarchive it on GitHub, set `archived: true` in
`repos/R.yaml`, then plan and apply.

## Gates (`--require`)

The summary line gains ` CREATES REPOSITORY` when the plan creates the
repository and ` live-not-in-yaml=<n>` when the root's `unmanaged` output
lists live objects the YAML does not declare (each is printed as
`  live, not in YAML: <section>[<key>]`). The environment `github-pages`
and its deployment branch policies are not listed while the YAML does not
declare `github-pages`: GitHub creates them whenever Pages is on. Declared,
`github-pages` is managed like any environment, and `export` still writes
it, so `export --check` reports it for a repository whose Pages the engine
turned on. Gates read `resource_changes` of
`tofu show -json`, never the summary text, and ignore output changes:

- `adopt-clean` fails on a repository create, on live objects not in YAML,
  or on a plan that is not adopt-clean;
- `no-changes` fails on a repository create, on live objects not in YAML, or
  on any resource change (an outputs-only plan passes); it also fails when
  the GitHub token expires within 14 days (`token expires <date>; rotate it`);
- `creates-repo` (single `plan` only) fails unless the plan creates the
  repository, and on any import, delete or live object not in YAML.

A stack that fails its gate has its plan file removed and its summary line
becomes `<stack>: error: gate <req> failed: <reason>`, so neither `apply` nor
`apply-all` applies anything from it; the command exits 1. The token-expiry
check of `no-changes` is the exception: it keeps every plan file and summary
line (so `apply` and `apply-all` can still apply them), prints `token
expires <date>; rotate it` and exits 1. A token expiring within 30 days
also adds `# warning: …` to `summary.txt`.
