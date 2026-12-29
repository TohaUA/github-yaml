# Manage Dependabot with an ecosystem selection

In a config repository, select the enabled ecosystems in `repos/demo.yaml`.

```yaml
dependabot:
  ecosystems: [gomod, github-actions]
```

Define their update blocks and label metadata once in `dependabot-policy.yaml` at the config root.

```yaml
labels:
  dependencies: {color: "0366d6", description: Dependency updates}
  ci: {color: "1d76db", description: Continuous integration}
ecosystems:
  gomod:
    - directory: /
      schedule: {interval: weekly}
      labels: [dependencies]
  github-actions:
    - directory: /
      schedule: {interval: weekly}
      labels: [dependencies, ci]
```

A repository that needs different update blocks has its own file, `dependabot/demo.yaml`, next to `repos/demo.yaml`.

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/TohaUA/github-yaml/<version>/schema/dependabot-repo.schema.json
ecosystems:
  gomod:
    - directories: [/service, /tools]
      schedule: {interval: weekly}
      labels: [dependencies]
```

Each ecosystem contains an ordered list of Dependabot update blocks. The engine supplies `package-ecosystem` from the selection. A repository's override file replaces the shared list for that ecosystem; ecosystems it does not name keep the shared list. Dependabot options such as `groups`, `ignore`, `target-branch` and `commit-message` pass through. Top-level `registries` and `multi-ecosystem-groups` can also be shared or overridden by name. Use Dependabot secret references for registry credentials. Only referenced registries and groups appear in the generated file. Repository-specific label definitions override shared metadata.

## Per-repository files

- The file is `dependabot/<repo>.yaml`, a direct child of `dependabot/` at the config root, with the `.yaml` extension. Its name must equal the repository file's name exactly, case included: `dependabot/Demo.yaml` does not belong to `repos/demo.yaml`. It takes `labels`, `ecosystems`, `registries` and `multi-ecosystem-groups`, and starts with a `dependabot-repo` `$schema` header. An empty file means no override. An override is read only when `repos/<repo>.yaml` selects `dependabot.ecosystems`; without a selection the file is ignored.
- `validate` fails on an orphan: a `dependabot/<repo>.yaml` without a `repos/<repo>.yaml`, or one whose name differs only in case. `dependabot` must be a directory.
- Keep an override in one place. A repository that has both `dependabot/<repo>.yaml` and an entry under `repositories:` in `dependabot-policy.yaml` is refused.
- `repositories:` in `dependabot-policy.yaml` is deprecated since v0.8.0 and will be removed in a later release. It still works; `validate` warns about it. `github-yaml upgrade` moves each entry, with its comments, into `dependabot/<repo>.yaml` and then removes the `repositories` key. It refuses a key that is not a plain repository name or that equals another key ignoring case, and an existing override file whose content differs. It also refuses a policy that uses YAML anchors, aliases or merge keys, which `validate` refuses in every config file. It notes an entry that has no `repos/` file or matches one only in case. The new files are untracked: commit them with `git add -A`.
- A pull request plans only the stacks its files feed. `dependabot/<repo>.yaml` feeds that repository's stack only; `dependabot-policy.yaml` feeds every repository stack.
- `rename` moves `dependabot/<from>.yaml` with `git mv`. Inside a git work tree it refuses when the override is untracked (`git add` it first); it also refuses when `dependabot-policy.yaml` still has a `repositories` entry for either name, or when a different file already sits at the target. `forget` removes the override and stages its deletion; it leaves a `repositories` entry alone.

Run `github-yaml validate`, then preview the generated YAML with `github-yaml dependabot --repo demo`. Normal `plan` and `plan-all` include file drift and required labels. For a repository with an authoritative `labels` map, the OpenTofu plan adds policy labels to that map. An existing label declaration wins for its name, case, color and description. When labels are unmanaged, the API step creates just the missing names and leaves existing labels alone.

Apply proposes a changed configuration through a pull request on the default branch. Review and merge the target repository PR to activate the change. The same plan reuses its proposal branch on retry. The default branch continues to show file drift until the PR merges. The write token needs Contents and Pull requests write for file proposals, and Issues write for additive labels. Existing `.github/dependabot.yaml` files keep their spelling. Equivalent YAML keeps the original comments and formatting.

Removing the selection or setting `ecosystems: []` releases file management and leaves the file in place. Archived repositories are frozen. Repositories configured as forks cannot opt in. To adopt an existing file, compare the preview with its live configuration before merging the config change. For a config repository's own scaffold-managed file, the selection must render equivalent YAML.

## GitHub Apps for the Dependabot step

By default the Dependabot step uses the tokens the rest of the run uses: the read token reads each selected repository's Dependabot file and labels at plan, and the write token creates the missing labels, the proposal branch and the pull request at apply, so the pull request is opened by that token's account.

With `ci.dependabot_apps: true` in `github-yaml.yaml`, CI does that step with two GitHub Apps of its own, for kind `user` and kind `org` alike. The pull request in the target repository is then opened by the write App's bot, and the run's other tokens need no Pull requests permission for it.

```yaml
ci:
  dependabot_apps: true
```

1. Create two GitHub Apps under the owner's account, without a webhook, and install each on the repositories that select `dependabot.ecosystems` (or on all repositories). Repository permissions, from GitHub's REST permission tables and not yet confirmed on a canary:
   - the Dependabot read App: Metadata read, Contents read, and Issues read (labels, for a repository whose `labels` map is not managed);
   - the Dependabot write App: Metadata read, Contents read and write (the proposal branch and the file), Pull requests read and write (the pull request), and Issues read and write (missing labels).
2. Store each App's client ID (`Iv23…`, "Client ID" on the App's settings page) and a private key as secrets of the config repository: `GHYAML_DEPENDABOT_READ_APP_CLIENT_ID` and `GHYAML_DEPENDABOT_READ_APP_KEY` as repository secrets; `GHYAML_DEPENDABOT_WRITE_APP_CLIENT_ID` and `GHYAML_DEPENDABOT_WRITE_APP_KEY` as secrets of the environment `apply`, and of `apply-review` where the repository has one. A write App secret stored as a repository secret fails the plan job's Secrets present step.
3. Set the key and run `github-yaml upgrade`: the plan-apply caller then passes `dependabot_apps: true` and the four secrets. Commit the caller with the config change.

How it works: the plan job mints an installation token of the read App before Plan, and the apply job one of the write App before Apply (and one of the read App before Plan again). Each lasts one hour and reaches the CLI as `GITHUB_YAML_DEPENDABOT_TOKEN`. The CLI uses that variable, when it is set, for the Dependabot step only; OpenTofu never gets it.

Limits:

- A selected repository the Apps are not installed on fails at the Dependabot step: a private one at plan (GitHub answers 404 for the repository), a public one at apply, when the write is refused. Not confirmed on a canary.
- Preflight's warning about labels a live Dependabot file names keeps the run's read token: it reads the file of every repository, selected or not.
- An installation token lasts one hour, and one is minted per step. A Plan or an Apply that runs longer (many stacks, or long rate-limit waits) fails at the Dependabot step of a later stack with GitHub's 401; run the workflow again to finish.
- Local runs (`task plan`, `task apply`) keep the token from `op.env`, unless `GITHUB_YAML_DEPENDABOT_TOKEN` is set in the environment. The CLI does not mint App tokens.
- Removing the key and running `upgrade` returns the caller to the run's tokens; the Apps and their secrets can then be deleted.
