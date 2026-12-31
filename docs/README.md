# github-yaml documentation

Start with the [README](../README.md): what github-yaml does, what it needs
and the quick start. Complete config repositories are in
[`examples/`](../examples/README.md).

## Guides

- [Manage repositories](how-to/repositories.md): adopt, create, change, rename,
  archive and retire them.
- [Manage an organization](how-to/organization.md): members, teams, runner
  groups and settings.
- [Handle drift](how-to/drift.md): GitHub no longer matches the YAML.
- [Recover from a failed run](how-to/recover.md): exit 75, state that was not
  pushed, locks and tainted repositories.
- [Rotate credentials](how-to/rotate-credentials.md): tokens and the state
  key.
- [Split public and private repositories](how-to/split-by-visibility.md) over
  two config repositories.
- [Set up CI](how-to/set-up-ci.md): tokens, secrets and environments, step by
  step.
- [CI for config repositories](ci.md), the reference: plan on pull requests, apply on
  `main`, adoption, key rotation and engine updates from GitHub Actions.
- [Manage Dependabot](dependabot.md): update settings and labels from one
  policy file.
- [How github-yaml works](explanation/how-it-works.md): how the CLI runs
  OpenTofu, and why it never deletes a repository.
- [Upgrades and compatibility](upgrading.md): how to move a config repository
  to a new release, and what each release changed.

## Reference

- [CLI](reference/cli.md): every command and flag.
- [Config files](reference/config/): every key of every file, with its type
  and default. The files are
  [`github-yaml.yaml`](reference/config/github-yaml.md),
  [`repos/<repo>.yaml` and `defaults.yaml`](reference/config/repo.md),
  [`org/org.yaml`](reference/config/org.md),
  [`org/members.yaml`](reference/config/members.md),
  [`org/teams.yaml`](reference/config/teams.md),
  [`org/runner-groups.yaml`](reference/config/runner-groups.md),
  [`org/custom-properties.yaml`](reference/config/custom-properties.md),
  [`org/rulesets.yaml`](reference/config/org-rulesets.md),
  [`dependabot-policy.yaml`](reference/config/dependabot-policy.md) and
  [`dependabot/<repo>.yaml`](reference/config/dependabot-repo.md).
- [The config repository](reference/config-repo.md): what `init` and `upgrade`
  write, and the 1Password prompt.
- [Export](reference/export.md): what `export` reads, writes and only reports.
- [Organization features](reference/organization-features.md): custom
  properties, organization rulesets and Actions OIDC claims.
- [Planning and applying](reference/planning.md): `plan-all` and `apply-all`,
  preflight, import resolution, plan classification and gates.
- [State](reference/state.md): encrypted state in git, the state key and its
  rotation, and how `rename` and `forget` move state.
- [Limits, retries and run flags](reference/limits.md): rate limits, retries,
  the flags of a run, its timing lines, and exit 75.
- [Plan output](reference/plan-output.md): summary lines, the digest, the
  safe and unsafe reasons, and the `--require` gates.
- [Exit codes](reference/exit-codes.md): what each code means, per command.
- [Token permissions](reference/permissions.md): what each CI token needs.
- [CI workflows](reference/ci-workflows.md): inputs, secrets and outputs of
  the reusable workflows.

## Contributing

- [Contributing](../CONTRIBUTING.md) and
  [working in the engine](../AGENTS.md).
- [Adding a repository setting](maintainers/adding-a-repository-setting.md).
- [Preparing a release](maintainers/release-process.md).
- [OpenTofu spike findings](opentofu-spike.md): the experiments behind the
  engine's OpenTofu design.
