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
repositories:
  demo:
    ecosystems:
      gomod:
        - directories: [/service, /tools]
          schedule: {interval: weekly}
          labels: [dependencies]
```

Each ecosystem contains an ordered list of Dependabot update blocks. The engine supplies `package-ecosystem` from the selection. A repository override replaces the shared list for that ecosystem. Dependabot options such as `groups`, `ignore`, `target-branch` and `commit-message` pass through. Top-level `registries` and `multi-ecosystem-groups` can also be shared or overridden by name. Use Dependabot secret references for registry credentials. Only referenced registries and groups appear in the generated file. Repository-specific label definitions override shared metadata.

Run `github-yaml validate`, then preview the generated YAML with `github-yaml dependabot --repo demo`. Normal `plan` and `plan-all` include file drift and required labels. For a repository with an authoritative `labels` map, the OpenTofu plan adds policy labels to that map. An existing label declaration wins for its name, case, color and description. When labels are unmanaged, the API step creates just the missing names and leaves existing labels alone.

Apply proposes a changed configuration through a pull request on the default branch. Review and merge the target repository PR to activate the change. The same plan reuses its proposal branch on retry. The default branch continues to show file drift until the PR merges. The write token needs Contents and Pull requests write for file proposals, and Issues write for additive labels. Existing `.github/dependabot.yaml` files keep their spelling. Equivalent YAML keeps the original comments and formatting.

Removing the selection or setting `ecosystems: []` releases file management and leaves the file in place. Archived repositories are frozen. Repositories configured as forks cannot opt in. To adopt an existing file, compare the preview with its live configuration before merging the config change. For a config repository's own scaffold-managed file, the selection must render equivalent YAML.
