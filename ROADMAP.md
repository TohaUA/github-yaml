# Roadmap

What is planned for github-yaml after v0.4.1, in the order it is meant to ship.
Before 1.0 a minor release may rename or remove keys; each one ships its
migrations (see [docs/upgrading.md](docs/upgrading.md)). Nothing here is a
promise of a date. The [releases page](https://github.com/TohaUA/github-yaml/releases)
and `docs/releases/` record what has shipped.

## Shipped

- **v0.2:** OpenTofu, encrypted state in git, the CI scaffold, visibility scope.
- **v0.3:** reusable workflows owned by `upgrade`; unsafe plans held until
  `approve_digest` names the digest of the plan the owner read; CI adoption for
  private-scope user config repos; detection of scheduled workflows that
  GitHub disabled.
- **v0.4:** CI for organization config repos (state mode git), `ci.unsafe`,
  repositories archived instead of deleted, GitHub Apps named by client ID.

## Next

### v0.4.2 (patch)

- Refresh the README's Status section (it still describes v0.2).
- Public config repos: preflight fails when the `apply-review` environment has
  no required reviewer, since an unsafe plan would then apply unreviewed.
- Export: say that code scanning default setup is unavailable on a private
  repository without GitHub Code Security (a plan limit), instead of "not
  readable with this token".

### v0.5.0: adoption without a local run

Today `ghyaml-adopt.yml` serves user config repos in private scope only.
Organization config repos and public-scope config repos still adopt a new
repository with a local `export` and a pull request.

- `ghyaml-adopt.yml` gains `kind: org`, with the read App for export and plan.
- Public scope: adoption writes `unsupported.txt` to the state repository, not
  the public config repo, and prints no attribute values in public logs.
- `init` and `upgrade` render the adopt caller for both.

### v0.6.0: documentation in two tracks

- **Sources of truth:** a command registry with `help [cmd]`, schema
  descriptions for every key, generated reference pages (CLI, exit codes,
  config, plan output, permissions, CI workflows).
- **Doc tests:** checks for broken anchors, stale facts and unparsable
  commands, each with a test that proves it can fail.
- **Human docs:** a landing README that says in one screen whether
  github-yaml fits, tutorials, how-to pages split from the config repo
  template.
- **Managed config repo README:** a short managed README that links versioned
  how-to pages; owner text moves to `NOTES.md` (with a migration).
- **Agent files in the engine:** `AGENTS.md`, contributor skills, `llms.txt`.

## Later

- **Operator agent pack:** `AGENTS.md` rendered into config repos, opt-in
  skills (`agents:` config key), and evaluations run before each release.
- **Merge settings with a read-only token:** a module variant that leaves
  merge fields unmanaged when the plan token cannot read them, instead of
  requiring Contents: write on the read token.
- **App tokens in the CLI:** mint a GitHub App installation token for local
  organization runs instead of exporting one by hand.
- **`sync-forks`:** a command and scheduled workflow to keep forks in step
  with upstream (`mirror`, `pr` or `off` per fork).
- **Managed files:** `profiles:` that place files in repositories through the
  config repo; never on forks.
- **`community.interaction_limit`:** reserved; validate refuses it until it
  ships.

## Open questions

- **S3 state.** Locking (`backend.lock`), the empty-state push behind `rename`
  and `forget`, and key rotation in CI are proven on the local backend only.
  Either that work is finished, or S3 is marked experimental in favour of git
  state.
- **Team member login case.** Whether a team member login that differs only
  in case from the live one ever plans clean is not verified yet.
