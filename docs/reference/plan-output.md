# Plan output

What `plan` and `plan-all` write: the summary line of each stack, the
digest, `.plans/changes.txt`, the `--classify` reasons and the `--require`
gates. The two tables are generated from `internal/runner/docs.go`; the rest
of this page is hand text, which `TestPlanOutputDocs` checks against the code.

## Summary line

`plan-all` writes one line per stack to `.plans/summary.txt`, as
`<stack>: <summary>`, where `<stack>` is `repos/<name>` or `org`. A single
`plan` rewrites its stack's line there when `plan-all` wrote the file.

`<summary>` starts with OpenTofu's `Plan: …` line, `No changes.`, or
`Changes to outputs only (no Plan: line).` Then come these suffixes, in this
order, each only when it applies:

- `CREATES REPOSITORY`: the plan creates the repository itself.
- `live-not-in-yaml=<n>`: `<n>` live objects that the YAML does not declare
  and the plan does not delete.
- With `--classify`: `class=safe`, or `class=unsafe(<reasons>)` with the
  [reasons](#reasons) comma-joined.

A stack that failed has the line `<stack>: error: <first line of the error>`.
A stack that failed a [gate](#gates---require) has
`<stack>: error: gate <gate> failed: <reason>`, and its plan file is removed.

## Digest

Below the stack lines, `.plans/summary.txt` carries `# ` comment lines
(`# retries: <n>, waited: <d>`, and a `# warning: …` line when the GitHub
token expires within 30 days). Its last line is the trailer
`# digest: sha256:<64hex>`.

The digest is a sha256 over the summary's stack lines, over
`.plans/changes.txt` and, in state mode git, over the state blob each stack
was planned against. Comment lines do not change it. `plan-all` prints the
same value on stdout as `digest: sha256:<64hex>`. A later single `plan`
drops the trailer, because `changes.txt` then no longer describes the whole
tree. How CI uses the digest to approve a held plan is in [CI](../ci.md).

## changes.txt

`plan-all` writes `.plans/changes.txt`: one line per planned change of every
planned stack, sorted, in two forms:

```text
<stack> <address> <action> after=<64hex>
<stack> api:<key> <method> want=<64hex>
```

The first is a resource change. `<action>` is the change's own action, such
as `create`, `update`, `delete`, `forget` or `read`; `replace` for a delete
and a create in either order; and `import` for a no-op that imports.
`after=` is the sha256 of the planned values. Other no-ops are left out, as
are the engine's plan-time guards `terraform_data.schema` and
`terraform_data.guard`. The second is a write of the API step, and
`want=` is the sha256 of the value it writes. Both hashes are whole, so the
digest binds the planned values.

## Reasons

`--classify` names a plan unsafe with these fixed tokens, in this order. A
reason never names a repository, a resource or a value.

<!-- BEGIN GEN:reasons -->
| Reason | Meaning and typical cause |
|---|---|
| `delete` | A managed resource is planned for deletion. Typical cause: an entry removed from the YAML, such as a ruleset, a deploy key or a variable. |
| `replace` | A resource is planned as a delete and a create, in either order. Typical cause: a change to an attribute the provider cannot update in place. |
| `forget` | A resource is planned to leave the state while it stays on GitHub. Typical cause: a repository that no longer manages labels; the engine forgets the labels resource so that no label is deleted. |
| `labels-shrink` | The issue labels resource, updated, deleted or replaced, no longer holds a label name it held. Typical cause: a label removed from or renamed in `labels`; apply deletes the live label. |
| `ruleset-weakened` | A ruleset is deleted or replaced, its enforcement goes from active to evaluate or disabled, or an active ruleset is updated in a way not known to tighten it. Typical cause: a rule, a required check or a review requirement removed, or a bypass actor added. |
| `ruleset-narrowed` | An active organization ruleset is updated so its repository selection may now leave out a repository it held, which removes the ruleset's protection from that repository. Typical cause: a name pattern or property value removed from `include`, one added to `exclude`, `protected` changed, a property condition added to or removed from `include`, the selector switched between `names` and `properties`, or a selection the plan cannot know yet. A name pattern added to `include`, a value added to a property condition already in `include`, and anything removed from `exclude` are not flagged. |
| `ruleset-bypass-unreadable` | An active ruleset is updated in place while GitHub does not return its bypass actors to the plan's token (the read App needs write access to the ruleset to see them), and the update changes more than its bypass actors without loosening anything else. The plan cannot show whether the update adds a bypass actor, so it is held for review; the stack also warns `bypass actors not compared`. A loosening is `ruleset-weakened` instead. Typical cause: a ruleset with `bypass:` in the YAML that also gains a rule or a stricter review requirement in the same change, or one renamed on GitHub, which the plan names back. A ruleset renamed in the YAML is a delete and a create instead. |
| `protection-weakened` | A branch protection is updated in a way not known to tighten it. Typical cause: a required check or review requirement removed, or deletions or force pushes allowed. |
| `archive` | An existing repository is planned to turn archived on. Typical cause: `archived: true` set in the repository's file. |
| `visibility` | An existing repository's visibility changes, or is unknown until apply. Typical cause: `visibility` changed in the repository's file. |
| `collaborator-removed` | A repository's collaborators lose a user or a team; a permission change alone is not a removal. Typical cause: an entry removed from `access.collaborators` or `access.teams`. |
| `permission-raised` | A create or update grants an admin-like level: an org membership turning admin, a team member turning maintainer, or a repository collaborator or team raised to maintain or admin. Typical cause: a new admin, maintainer or high-permission grant in the YAML, including on a new repository. |
| `community-loosened` | An API change makes a community setting looser than its live value: `pull_request_creation` all, a less strict `fork_pr_approval`, `private_vulnerability_reporting` false, or `code_scanning_default_setup` not-configured. A repository the plan creates has no live value, so nothing loosens there. Typical cause: one of those `community` keys relaxed in the YAML. |
| `alerts-disabled` | Dependabot alerts (`github_repository_vulnerability_alerts`) may turn off: an update or replace whose `enabled` is true before and not true, or unknown, after (an import with hidden drift counts), or a create whose `enabled` is not true or is unknown, unless the plan also creates the repository. Typical cause: `security.vulnerability_alerts` turned off in the YAML, or a repository unarchived (or archived on GitHub only) whose YAML does not turn alerts on. |
| `property-changed` | An organization custom property definition is updated in a way that can change or clear repository values or who may set them (`value_type`, `required`, `default_value` or `values_editable_by` changed, or an allowed value removed), or a repository's custom property value is updated, or created on a repository the plan does not create. A value decides which organization rulesets select the repository and its `repo_property_<name>` OIDC claims. Typical cause: a definition edited in `org/custom-properties.yaml`, or a value changed in `custom_properties`; adding an allowed value or changing the description is safe. |
| `property-cleared` | The API step plans to clear a repository custom property value that the YAML does not set, which removes data from the repository. Typical cause: a value set on GitHub but not in the repository's file or `defaults.yaml`, once `org/custom-properties.yaml` exists. |
| `oidc-claims-changed` | The organization's OIDC subject template is created, updated or deleted (a create replaces GitHub's default `sub` for every repository of the org), or a custom property is removed from the OIDC inclusion list. Cloud trust policies match on these claims, so either can lock workflows out. Typical cause: `oidc.subject_claims` or `oidc.custom_properties` changed in `org/org.yaml`; adding an inclusion is safe, and removing `oidc.subject_claims` is `forget`. |
| `self` | Something is planned (a resource change, an import or an API change) for one of the owner's config or state repositories: the config repository, the state repository (`GITHUB_YAML_STATE_REPO`) or a name in `repos.self`, compared case-insensitively. A rename away from or onto such a name counts. Typical cause: a change to the repository that runs github-yaml itself. |
| `unreadable` | The plan JSON does not parse, so the plan is never safe. Typical cause: a broken or truncated `tofu show -json` output. |
<!-- END GEN -->

### What counts as unsafe

`--classify` ends each stack's summary line in `class=safe` or
`class=unsafe(<reasons>)`. Unsafe: a delete, replace or forget; a shrinking
label set; a ruleset removed or its enforcement lowered, or, while it stays
active, a rule removed or loosened, a condition narrowed or a bypass actor
added (`ruleset-weakened`, for repository and organization rulesets); an
active organization ruleset whose repository selection may now leave out a
repository it held: a property value or name pattern removed from
`include`, one added to `exclude`, `protected` changed, the selector
switched, or a property condition added or removed (`ruleset-narrowed`;
adding a value or pattern to `include` is safe); an active ruleset whose
bypass actors the plan's token cannot read and that changes more than them
without loosening anything else, which includes undoing a rename made on
GitHub (`ruleset-bypass-unreadable`: the plan cannot show whether a bypass
actor is added; see [docs/ci.md](../ci.md#organizations)); a branch protection loosened in place: a
required setting turned off, deletions or force pushes allowed, fewer
required approvals, a status check or review block removed, any other
protection field changed (`protection-weakened`); `archived` turned on; a
visibility change; a collaborator removed; an organization member made
admin, a team member made maintainer, or a collaborator or team raised to
`maintain`, `admin` or a custom role, creates included, so a new
repository whose access grants `admin` or `maintain` is held for review
(`permission-raised`); a `community` value made looser; Dependabot alerts
turned off (`alerts-disabled`: an update of
`github_repository_vulnerability_alerts` whose `enabled` was true, an
import included, or a create of it whose `enabled` is not true, unless the
plan creates the repository too); a custom property definition updated in
a way that can change or clear repository values or who may set them:
`value_type`, `required`, `default_value` or `values_editable_by` changed,
or an allowed value removed (`property-changed`; adding an allowed value or
changing the description is safe; a `value_type` change is normally
planned as a replace, which is `replace`); a repository's custom property
value changed, or set on a repository the plan does not create (also
`property-changed`: a value decides which organization rulesets select the
repository and its `repo_property_<name>` OIDC claims; a value set on a
new repository, or imported unchanged, is safe); a repository's custom
property value cleared by the API step because the YAML does not set it
(`property-cleared`); a custom property removed from the organization's
OIDC inclusion list, or any create, update or delete of its OIDC subject
template (`oidc-claims-changed`; a create replaces GitHub's default `sub`;
adding an inclusion is safe, and removing `oidc.subject_claims`, which
forgets the template, is `forget`); any change to the config repository or the state repository,
renaming either included. Plans
are never removed for being unsafe.

## Gates (`--require`)

`--require <gate>` fails a stack whose plan does not pass the gate. The
reason after `gate <gate> failed:` joins the failed parts with `; `, in the
order listed. A failed gate exits 1.

<!-- BEGIN GEN:gates -->
| Gate | Passes when | Failed parts of the reason |
|---|---|---|
| `adopt-clean` | The plan holds nothing but imports and in-place updates of state-only attributes, creates no repository, finds no live object missing from the YAML, and the API step plans no write. | `CREATES REPOSITORY`; `live-not-in-yaml=<n>`; `not adopt-clean (<n> offending)`; `<n> api changes` |
| `no-changes` | The plan changes no resource (output changes do not count), creates no repository, finds no live object missing from the YAML, and the API step plans no write. Under this gate the run also fails, naming `token`, when the GitHub token expires within 14 days. | `CREATES REPOSITORY`; `live-not-in-yaml=<n>`; `<n> resource changes`; `<n> api changes` |
| `creates-repo` | `plan` only (one stack; `plan-all` refuses it). The plan creates the repository, imports nothing, deletes or replaces no other resource, and finds no live object missing from the YAML. | `no repository create`; `imports <n>`; `deletes <n>`; `live-not-in-yaml=<n>` |
<!-- END GEN -->
