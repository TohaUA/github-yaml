# Roadmap

What is planned for github-yaml after v0.4.1. The **Next** releases are listed
in the order they are meant to ship; **Later** and **Open questions** are not
ordered. Nothing here is a promise of a date. Before 1.0 a minor release may
rename or remove keys; each one ships its migrations (see
[docs/upgrading.md](docs/upgrading.md)). What has shipped is on the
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
  client ID and `apply-all` skipping unchanged stacks.

## Next

### v0.4.2 (patch)

- A public config repository: preflight fails when the `apply-review`
  environment has no required reviewer, since an unsafe plan or a state key
  rotation would then run unreviewed. Covers `ghyaml-plan-apply.yml` and
  `ghyaml-rotate.yml`. This is a new CI failure in a patch release, so
  `docs/upgrading.md` gets a note.
- Export: when code scanning default setup returns 403 because the repository
  has no Advanced Security (a plan limit), say so instead of "not readable
  with this token". Telling the two apart needs the response body, not the
  status alone.

### v0.5.0: organizations and public scope without a local run

Today `ghyaml-adopt.yml` serves user config repos whose scope is `private` or
`all` and whose repository is private, and `ghyaml-rotate.yml` serves user
config repos only. An organization config repo adopts a repository and rotates
its state key locally; a public config repo adopts locally.

- `ghyaml-adopt.yml` gains `kind: org`, with the read App for export and plan.
- `ghyaml-rotate.yml` gains `kind: org`.
- Public scope: adoption writes `unsupported.txt` to the state repository, not
  the public config repo, and prints no attribute values in public logs.
- `init` and `upgrade` render the callers for both.

### v0.6.0: documentation in two tracks

- **Sources of truth:** a command registry with `help [cmd]`, schema
  descriptions for every key, generated reference pages (CLI, exit codes,
  config, plan output, permissions, CI workflows).
- **Doc tests:** extend `internal/docfacts` with general checks for broken
  anchors and unparsable commands, each with a test that proves it can fail.
- **Human docs:** a landing README that says in one screen whether
  github-yaml fits, tutorials, how-to pages split from the config repo
  template.
- **Managed config repo README:** a short README that `upgrade` owns and that
  links versioned how-to pages; owner text moves to `NOTES.md` (with a
  migration).
- **Agent files in the engine:** `AGENTS.md`, contributor skills, `llms.txt`.

## Later

- **Operator agent pack:** `AGENTS.md` rendered into config repos, opt-in
  skills (`agents:` config key), and evaluations run before each release.
- **Merge settings with a read-only token:** a module variant that leaves
  merge fields unmanaged when the plan token cannot read them, instead of
  requiring Contents: write on the read token.
- **App tokens in the CLI:** in a local organization run, the CLI's own
  requests (preflight, import resolution, export) and the state branch clone
  and push use the operator's `gh` token; OpenTofu already uses the App. The
  CLI would mint an App installation token for them instead.
- **`fork-sync`:** the command and a scheduled workflow that act on the
  existing `fork.sync` key (`mirror`, `pr` or `off`), which is validated
  today but read by nothing.
- **Repository files (`profiles:`):** files placed in repositories through the
  config repo; never on forks.
- **`community.interaction_limit`:** reserved; validate refuses it until it
  ships.

## Open questions

- **S3 state.** Locking (`backend.lock`) and the empty-state push behind
  `rename` and `forget` are proven on the local backend only, and S3 has no
  CI (`ci:` is refused) and no `rekey`. Either S3 gets them, or it is marked
  experimental in favour of git state.
- **Team member login case.** A configured key whose spelling differs in case
  from the state's is refused (see `terraform/modules/organization/README.md`).
  Whether a team member login whose case differs from GitHub's own spelling
  still plans clean is not verified.
