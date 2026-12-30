package runner

// ReasonDoc documents one --classify reason token (docs/reference/
// plan-output.md, "Reasons").
type ReasonDoc struct{ Token, Meaning string }

// ReasonDocs lists the --classify reasons in the order ClassifyStack reports
// them (reasonOrder), then ReasonUnreadable, each with what it means and its
// typical cause. TestReasonDocs_CoverEveryReason keeps it equal to
// reasonOrder.
func ReasonDocs() []ReasonDoc {
	return []ReasonDoc{
		{ReasonDelete, "A managed resource is planned for deletion. Typical cause: an entry removed from the YAML, such as a ruleset, a deploy key or a variable."},
		{ReasonReplace, "A resource is planned as a delete and a create, in either order. Typical cause: a change to an attribute the provider cannot update in place."},
		{ReasonForget, "A resource is planned to leave the state while it stays on GitHub. Typical cause: a repository that no longer manages labels; the engine forgets the labels resource so that no label is deleted."},
		{ReasonLabelsShrink, "The issue labels resource, updated, deleted or replaced, no longer holds a label name it held. Typical cause: a label removed from or renamed in `labels`; apply deletes the live label."},
		{ReasonRulesetWeakened, "A ruleset is deleted or replaced, its enforcement goes from active to evaluate or disabled, or an active ruleset is updated in a way not known to tighten it. Typical cause: a rule, a required check or a review requirement removed, or a bypass actor added."},
		{ReasonRulesetNarrowed, "An active organization ruleset is updated so its repository selection may now leave out a repository it held, which removes the ruleset's protection from that repository. Typical cause: a name pattern or property value removed from `include`, one added to `exclude`, `protected` changed, a property condition added to or removed from `include`, the selector switched between `names` and `properties`, or a selection the plan cannot know yet. A name pattern added to `include`, a value added to a property condition already in `include`, and anything removed from `exclude` are not flagged."},
		{ReasonRulesetBypassUnreadable, "An active ruleset is updated in place while GitHub does not return its bypass actors to the plan's token (the read App needs write access to the ruleset to see them), and the update changes more than its bypass actors without loosening anything else. The plan cannot show whether the update adds a bypass actor, so it is held for review; the stack also warns `bypass actors not compared`. A loosening is `ruleset-weakened` instead. Typical cause: a ruleset with `bypass:` in the YAML that also gains a rule or a stricter review requirement in the same change, or one renamed on GitHub, which the plan names back. A ruleset renamed in the YAML is a delete and a create instead."},
		{ReasonProtectionWeakened, "A branch protection is updated in a way not known to tighten it. Typical cause: a required check or review requirement removed, or deletions or force pushes allowed."},
		{ReasonArchive, "An existing repository is planned to turn archived on. Typical cause: `archived: true` set in the repository's file."},
		{ReasonVisibility, "An existing repository's visibility changes, or is unknown until apply. Typical cause: `visibility` changed in the repository's file."},
		{ReasonCollaboratorRemoved, "A repository's collaborators lose a user or a team; a permission change alone is not a removal. Typical cause: an entry removed from `access.collaborators` or `access.teams`."},
		{ReasonPermissionRaised, "A create or update grants an admin-like level: an org membership turning admin, a team member turning maintainer, or a repository collaborator or team raised to maintain or admin. Typical cause: a new admin, maintainer or high-permission grant in the YAML, including on a new repository."},
		{ReasonCommunityLoosened, "An API change makes a community setting looser than its live value: `pull_request_creation` all, a less strict `fork_pr_approval`, `private_vulnerability_reporting` false, or `code_scanning_default_setup` not-configured. A repository the plan creates has no live value, so nothing loosens there. Typical cause: one of those `community` keys relaxed in the YAML."},
		{ReasonAlertsDisabled, "Dependabot alerts (`github_repository_vulnerability_alerts`) may turn off: an update or replace whose `enabled` is true before and not true, or unknown, after (an import with hidden drift counts), or a create whose `enabled` is not true or is unknown, unless the plan also creates the repository. Typical cause: `security.vulnerability_alerts` turned off in the YAML, or a repository unarchived (or archived on GitHub only) whose YAML does not turn alerts on."},
		{ReasonPropertyChanged, "An organization custom property definition is updated in a way that can change or clear repository values or who may set them (`value_type`, `required`, `default_value` or `values_editable_by` changed, or an allowed value removed), or a repository's custom property value is updated, or created on a repository the plan does not create. A value decides which organization rulesets select the repository and its `repo_property_<name>` OIDC claims. Typical cause: a definition edited in `org/custom-properties.yaml`, or a value changed in `custom_properties`; adding an allowed value or changing the description is safe."},
		{ReasonPropertyCleared, "The API step plans to clear a repository custom property value that the YAML does not set, which removes data from the repository. Typical cause: a value set on GitHub but not in the repository's file or `defaults.yaml`, once `org/custom-properties.yaml` exists."},
		{ReasonOIDCClaimsChanged, "The organization's OIDC subject template is created, updated or deleted (a create replaces GitHub's default `sub` for every repository of the org), or a custom property is removed from the OIDC inclusion list. Cloud trust policies match on these claims, so either can lock workflows out. Typical cause: `oidc.subject_claims` or `oidc.custom_properties` changed in `org/org.yaml`; adding an inclusion is safe, and removing `oidc.subject_claims` is `forget`."},
		{ReasonSelf, "Something is planned (a resource change, an import or an API change) for one of the owner's config or state repositories: the config repository, the state repository (`GITHUB_YAML_STATE_REPO`) or a name in `repos.self`, compared case-insensitively. A rename away from or onto such a name counts. Typical cause: a change to the repository that runs github-yaml itself."},
		{ReasonUnreadable, "The plan JSON does not parse, so the plan is never safe. Typical cause: a broken or truncated `tofu show -json` output."},
	}
}

// reasonDocGaps returns the tokens of order that docs does not document, in
// order.
func reasonDocGaps(order []string, docs []ReasonDoc) []string {
	have := map[string]bool{}
	for _, d := range docs {
		have[d.Token] = true
	}
	var gaps []string
	for _, r := range order {
		if !have[r] {
			gaps = append(gaps, r)
		}
	}
	return gaps
}

// GateDoc documents one --require gate (docs/reference/plan-output.md,
// "Gates"). FailsOn quotes the parts CheckRequire can join into its reason.
type GateDoc struct{ Name, Passes, FailsOn string }

// GateDocs lists the --require gates; TestGateDocs_MatchCheckRequire keeps
// it equal to the Require* constants and to CheckRequire's parts.
func GateDocs() []GateDoc {
	return []GateDoc{
		{RequireAdoptClean,
			"The plan holds nothing but imports and in-place updates of state-only attributes, creates no repository, finds no live object missing from the YAML, and the API step plans no write.",
			"`CREATES REPOSITORY`; `live-not-in-yaml=<n>`; `not adopt-clean (<n> offending)`; `<n> api changes`"},
		{RequireNoChanges,
			"The plan changes no resource (output changes do not count), creates no repository, finds no live object missing from the YAML, and the API step plans no write. Under this gate the run also fails, naming `token`, when the GitHub token expires within 14 days.",
			"`CREATES REPOSITORY`; `live-not-in-yaml=<n>`; `<n> resource changes`; `<n> api changes`"},
		{RequireCreatesRepo,
			"`plan` only (one stack; `plan-all` refuses it). The plan creates the repository, imports nothing, deletes or replaces no other resource, and finds no live object missing from the YAML.",
			"`no repository create`; `imports <n>`; `deletes <n>`; `live-not-in-yaml=<n>`"},
	}
}
