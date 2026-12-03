# Roadmap

What is planned for github-yaml after v0.4.2. **Next** is in shipping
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
  `apply-review`, and export names the code-scanning plan limit.

## Next

### v0.4.3 (patch): fixes from creating repositories

- The state clone check compares the configured remote, not the URL after
  `url.*.insteadOf` rewrites. Today a global rewrite to SSH fails every plan
  after the first with ".state/ is a clone of another state location".
- `allow_forking: false` on an organization that already forbids forking of
  private repositories returns 422 and leaves the new repository tainted.
- A repository whose create failed before GitHub returned an ID can be
  neither planned nor forgotten; `forget` handles it.
- A new repository with vulnerability alerts off no longer fails with 422
  when the engine turns automated security fixes off.

### v0.5.0: organizations and public scope without a local run; provider deprecations

- `ghyaml-adopt.yml` and `ghyaml-rotate.yml` gain `kind: org`. An adopt pull
  request opened by the workflow runs its CI once an organization owner
  approves the run.
- Public scope: adoption runs in CI. `unsupported.txt` goes to the state
  repository only, and public logs show counts, not attribute values.
- `init` and `upgrade` render the callers for both.
- `pages` and `vulnerability_alerts` move from `github_repository` to their
  own resources, which the first v0.5.0 plan imports without changing
  anything on GitHub. Removing either new resource is classified unsafe.
  `has_downloads` is no longer managed: `features.downloads` is removed, and
  `upgrade` deletes it from config files.

### After v0.5.0, in this order

1. **Documentation sources of truth:** `help [command]`, a description for
   every schema key, reference pages generated from the code, doc tests that
   prove they can fail, and `AGENTS.md` for contributors.
2. **Faster CI for large configs:** a pull request plans only the stacks its
   files feed; the apply job re-plans only the stacks the plan changed;
   `plan-all` logs per-stack phase times and API usage, and `--jobs` rises
   only if those numbers show room. Changes the plan digest, so a plan held
   under an earlier version is held again.
3. **Human documentation:** a landing README, tutorials, how-to pages, and
   a short config repo README that `upgrade` owns, with owner text moved to
   `NOTES.md`.

## Later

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
  stack last applied. Scoping a push by its own diff would miss the change of
  a run GitHub cancelled, and a held or failed apply.

## Open questions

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
