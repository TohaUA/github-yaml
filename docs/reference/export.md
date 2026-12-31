# Export

What `export` reads from GitHub, what it writes, and what it only reports.

`export` only reads GitHub: REST `GET` requests, plus read-only GraphQL queries for classic branch protection rules (keyed by pattern, so `release/*` is one entry) and direct team members (token from `GH_TOKEN`, else
`GITHUB_TOKEN`; the scaffolded Taskfile passes `gh auth token`). It never
reads a secret value.

- `export --repo R` writes `repos/R.yaml`; plain `export` does that for
  every repository the owner has, but refuses to overwrite an existing
  `repos/*.yaml` unless `--overwrite` is given; `--missing` writes only the
  repositories that have no file yet.
- `export --org [--protected-admins a,b]` writes `org/{org,members,teams,runner-groups}.yaml`,
  and `org/custom-properties.yaml` and `org/rulesets.yaml` once opted in
  ([Organization features](organization-features.md)). Each protected admin must be an org admin; without the flag they are read
  from the committed `org/org.yaml`.
- Every writing export (all but `--check`, and `--check-unsupported` without
  `--update`) writes `unsupported.txt`: sorted `<stack>: <item>` lines. A
  full export replaces its `repos/` lines; `--repo`, `--org` and `--missing`
  replace only their stacks' lines. `rename` and `forget` move or drop a
  repository's lines. In scope `public` the file lives in the state
  repository, and the export commits and pushes it there in one
  `state: unsupported (<config-repo>@<sha>)` commit before it exits.
- `export --check` re-exports every committed file in memory and lists
  `differs: <path>` / `missing: <path>` (exit 1); it proves an adoption only
  until the first edit. `export --check-unsupported` compares only the live
  unsupported list with `unsupported.txt` (`+ <line>` / `- <line>`, exit 1),
  and `--update` rewrites `unsupported.txt` to accept it. An item either
  side records as not readable with the token is left out of the comparison
  and named on stderr (`export: <stack>: <item>: not readable, not
  compared`); it changes neither the output nor the exit code.
- Export writes no import IDs: `plan` resolves them on every run (see
  [Import resolution](planning.md#import-resolution)).
- Each run prints `unsupported: <stack>: <item>` for live settings the YAML
  contract cannot express (webhooks, Actions secrets, org rulesets of a
  config repo without `org/rulesets.yaml`, and push or enterprise-level org
  rulesets, enterprise-level custom properties and their values, a custom property's
  `regex` or `require_explicit_values`, unmodeled ruleset rules, environment reviewers, the built-in
  `Default` runner group when it is not at GitHub's defaults, the fork
  source of a non-public fork (`fork` is for public repositories only), settings
  the token cannot read, and so on). Settle each before the first apply.
- Every value is the one the provider reads back, so an adoption plan is
  import-only. Archived repositories omit `merge` and `allow_forking`,
  which the provider does not read for them, and
  `security.vulnerability_alerts` and `security.dependabot_security_updates`,
  which have no resource on an archived repository; their child resources
  are still exported. Collaborators of a personal repository are
  written as `push` (the provider requires it) and the owner is left out.
  Logins keep GitHub's casing. `pages` is always written as null (not
  managed; a live site is reported), and `security.secret_scanning*` only
  when GitHub returns both keys and no `advanced_security` (otherwise null
  and reported; always null, unreported, for an archived repository). A repository that now resolves under another owner
  or name (transferred, renamed, or a name that differs only in case) is an
  error containing `resolves to`; an empty repository is skipped by
  `export` (no file) and reported by `export --check` and
  `--check-unsupported`. `internal/export/repo.go` and `org.go` list
  the endpoint behind every key.

## Organization settings

`org.yaml` `settings` is filled from `GET /orgs/{org}`; every argument of
`github_organization_settings` except `billing_email`:

| `settings` key (provider argument) | `GET /orgs/{org}` field | When the field is null or absent |
|---|---|---|
| `advanced_security_enabled_for_new_repositories` | `advanced_security_enabled_for_new_repositories` | reported, not written |
| `blog` | `blog` | null: written as `""`; absent: reported, not written |
| `company` | `company` | null: written as `""`; absent: reported, not written |
| `default_repository_permission` | `default_repository_permission` | reported, not written |
| `dependabot_alerts_enabled_for_new_repositories` | `dependabot_alerts_enabled_for_new_repositories` | reported, not written |
| `dependabot_security_updates_enabled_for_new_repositories` | `dependabot_security_updates_enabled_for_new_repositories` | reported, not written |
| `dependency_graph_enabled_for_new_repositories` | `dependency_graph_enabled_for_new_repositories` | reported, not written |
| `description` | `description` | null: written as `""`; absent: reported, not written |
| `email` | `email` | null: written as `""`; absent: reported, not written |
| `has_organization_projects` | `has_organization_projects` | reported, not written |
| `has_repository_projects` | `has_repository_projects` | reported, not written |
| `location` | `location` | null: written as `""`; absent: reported, not written |
| `members_can_create_internal_repositories` | `members_can_create_internal_repositories` | reported, not written |
| `members_can_create_pages` | `members_can_create_pages` | reported, not written |
| `members_can_create_private_pages` | `members_can_create_private_pages` | reported, not written |
| `members_can_create_private_repositories` | `members_can_create_private_repositories` | reported, not written |
| `members_can_create_public_pages` | `members_can_create_public_pages` | reported, not written |
| `members_can_create_public_repositories` | `members_can_create_public_repositories` | reported, not written |
| `members_can_create_repositories` | `members_can_create_repositories` | reported, not written |
| `members_can_fork_private_repositories` | `members_can_fork_private_repositories` | reported, not written |
| `name` | `name` | null: written as `""`; absent: reported, not written |
| `secret_scanning_enabled_for_new_repositories` | `secret_scanning_enabled_for_new_repositories` | reported, not written |
| `secret_scanning_push_protection_enabled_for_new_repositories` | `secret_scanning_push_protection_enabled_for_new_repositories` | reported, not written |
| `twitter_username` | `twitter_username` | null: written as `""`; absent: reported, not written |
| `web_commit_signoff_required` | `web_commit_signoff_required` | reported, not written |
