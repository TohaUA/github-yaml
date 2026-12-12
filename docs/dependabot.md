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
