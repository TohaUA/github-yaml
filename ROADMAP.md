# Roadmap

What is planned for github-yaml after v0.9.1. **Next** is in shipping
order; only the next two releases have version numbers, because what ships
after them depends on how they go. **Later** and **Open questions** are not
ordered. There are no dates. Before 1.0 a minor release may rename or
remove keys; each one ships its migrations (see
[docs/upgrading.md](docs/upgrading.md)). Shipped releases are on the
[releases page](https://github.com/TohaUA/github-yaml/releases), in
`docs/releases/` from v0.3.1 on, and in `docs/upgrading.md` for earlier
versions.

## Shipped

- **v0.2:** OpenTofu, encrypted state in git, the CI scaffold, visibility
  scope; labels, community settings and forks; `--classify`; `rename`,
  `forget` and `rekey`.
- **v0.3:** reusable workflows owned by `upgrade`; unsafe plans held until
  `approve_digest` names the digest of the plan the owner read; CI adoption
  for user config repos with scope `private` or `all`; detection of scheduled
  workflows that GitHub disabled. Three v0.2.x warnings became errors.
- **v0.4.x:** CI for organization config repos (state mode git), `ci.unsafe`,
  repositories archived instead of deleted, a check for state left behind by a
  deleted repo file, `validate --ci-kind`; in v0.4.1, GitHub Apps named by
  client ID and `apply-all` skipping unchanged stacks; in v0.4.2, a public
  config repository fails preflight without a required reviewer on
  `apply-review`, and export names the code-scanning plan limit; in v0.4.3,
  four fixes from creating repositories: the state clone check compares the
  configured remote, not the URL after `url.*.insteadOf` rewrites;
  `allow_forking: false` is not sent where the organization forbids forking
  of private repositories (a reported 422); `forget --tainted-no-id` retires
  a tainted create that has no repository ID (refused without the flag); and
  a new repository with vulnerability alerts off no longer hits the reported
  422 from turning automated security fixes off.
- **v0.5.0:** organization adoption and state key rotation in CI
  (`ghyaml-adopt.yml` and `ghyaml-rotate.yml` with `kind: org`; an adopt
  pull request opened by the workflow runs its CI once an organization owner
  approves the run); public-scope adoption in CI, with `unsupported.txt` in
  the state repository only and counts, not values, in public logs; `init`
  and `upgrade` render both callers. `pages` and `vulnerability_alerts` move
  to their own resources (imported by the first plan, no change on GitHub);
  `has_downloads` is no longer managed and `upgrade` removes
  `features.downloads`.
- **v0.5.1:** an archived repository leaves Dependabot security updates
  unmanaged (#41).
- **v0.6.0:** Dependabot files and labels from ecosystem selections
  (`dependabot.ecosystems` in repo files, `dependabot-policy.yaml`, and
  `github-yaml dependabot --repo` to preview).
- **v0.7.0:** custom properties (`org/custom-properties.yaml` and
  repository `custom_properties`), organization rulesets selecting
  repositories by property or name (`org/rulesets.yaml`), Actions OIDC
  claims (`oidc` in `org/org.yaml`), each opt-in; `apply-all` applies the
  org stack before the repo stacks.
- **v0.7.1:** ruleset bypass actors the plan token cannot read are left out
  of the plan with a warning, instead of an unsafe update on every run
  (#57); an archived repository leaves secret scanning unmanaged (#47).
- **v0.8.0:** one plan per run: on `main` the apply job applies the plans
  the plan job sealed, instead of planning every stack again (#40); a pull
  request plans only the stacks its files feed; per-repository Dependabot
  overrides in `dependabot/<repo>.yaml`, moved there by `upgrade`
  (`repositories:` in `dependabot-policy.yaml` is deprecated); `help
  [command]`, reference pages generated from the code, and a description
  for every schema key (#48).
- **v0.9.0:** two opt-in CI features: GitHub Apps of their own for the
  Dependabot step (`ci.dependabot_apps`, #68), and an updater that opens
  the whole engine upgrade as one pull request, checked before it is
  pushed (`ci.engine_updates: updatecli`, `update-resolve` and
  `update-check`, #66). For kind `user`, a pull request run the owner did
  not start stops in preflight before any secret.
- **v0.9.1:** an active ruleset with hidden bypass actors that also changes
  something else is `ruleset-weakened` only when that change loosens it, and
  `ruleset-bypass-unreadable` otherwise (#71).

## Next

### In this order

1. **Faster CI, from data** (#40): with the phase times and API call counts
   `plan-all` prints, runner sizing and `--jobs`, and the cheaper
   per-stack steps they point to (a `tofu show` less per unchanged stack,
   `init` without the registry), plus a warning when a user-kind read
   token's remaining budget is below what a full plan needs.
2. **Human documentation:** a landing README, tutorials, how-to pages, and
   a short config repo README that `upgrade` owns, with owner text moved to
   `NOTES.md`.

## Later

- **Remove `repositories:`** from `dependabot-policy.yaml`: deprecated in
  v0.8.0, removed in a later release.
- **Operator agent pack:** `AGENTS.md` rendered into config repos, opt-in
  skills (`agents:` config key), and evaluations run before each release.
- **Merge settings with a read-only token:** a module variant that leaves
  merge fields unmanaged when the plan token cannot read them.
- **App tokens in the CLI:** in a local organization run, the CLI's own
  requests and the state branch clone and push use the operator's `gh`
  token; OpenTofu already uses the App.
- **`fork-sync`:** the command and a scheduled workflow for the existing
  `fork.sync` key, which is validated today but read by nothing.
- **Repository files (`profiles:`):** files placed in repositories through the
  config repo; never on forks.
- **`community.interaction_limit`:** reserved; validate refuses it until it
  ships.
- **Pushes that plan only changed stacks:** needs a record of the inputs each
  stack last applied (kept with the state), so a push plans only the stacks
  whose inputs differ from it. Scoping a push by its own diff would miss the
  change of a run GitHub cancelled, and a held or failed apply. A push would
  then no longer correct drift in stacks it does not touch; the daily drift
  check still reports it.

## Open questions

- **The v0.9.0 opt-ins on live repositories.** The Dependabot Apps'
  permission sets come from GitHub's REST permission tables, and the
  updater's three jobs, its kind `org` route and the actor of a reopened
  pull request are covered by tests of the scripts only. A canary run of
  each decides whether the documented permissions and review steps hold.
- **The owner check on pushes.** For kind `user`, preflight stops a pull
  request run the owner did not start, but not a push run. `update-check`
  keeps the updater from widening a caller's triggers; whether preflight
  should refuse such a push as well is open.

- **The provider's new HTTP client** (`legacy_client = false`) sends a
  stack's requests concurrently, but on a primary rate limit it fails the
  request where the legacy client waits. A spike decides whether the engine
  can retry that and whether its plans come out identical.
- **S3 state.** Locking (`backend.lock`) and the empty-state push behind
  `rename` and `forget` are proven on the local backend only, and S3 has no
  CI (`ci:` is refused) and no `rekey`. Either S3 gets them, or it is marked
  experimental in favour of git state.
- **Team member login case.** A configured key whose spelling differs in case
  from the state's is refused (see `terraform/modules/organization/README.md`).
  Whether a team member login whose case differs from GitHub's own spelling
  still plans clean is not verified.
