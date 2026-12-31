# Organization features

Custom properties, organization rulesets and Actions OIDC claims. Each is
opt-in: until a config repo opts in, github-yaml does not manage it.

## Custom properties

- Custom properties are opt-in. A config repo is opted in while
  `org/custom-properties.yaml` exists (an org config repo); `plan` uses the
  same rule. Opted in, `export --org` always writes that file (`{}` without
  a definition; enterprise-level definitions are reported, not written),
  a repository export writes `custom_properties` (its values of
  organization-level properties, leaving out a value equal to the
  property's default), and `export --check` compares both. Not opted in,
  every export, `--check` and `--check-unsupported` are as before custom
  properties were managed: no `custom_properties`, no file, and the
  definitions only counted in `org: org custom properties: <n> (not
  managed)`; a definition the YAML could not express (a `true_false` or
  `multi_select` default) fails nothing. The one exception is adoption: an
  `export --org` into a config repo with no `org/org.yaml` yet writes
  `org/custom-properties.yaml` when the organization has an
  organization-level definition, which opts it in, so the `export
  --missing` of `task adopt` that follows writes the values. To opt in
  later, create the file (`{}` is enough) and run `task accept-org` and
  `task accept -- <repo>` (or a full `export --overwrite`). Opted in (or
  adopting), a `true_false` or `multi_select` definition with a default
  fails `export --org`, naming the property (see below).
- A custom property's `default_value` is allowed only with `required:
  true`, and `required: true` needs a `default_value`: GitHub refuses a
  default on a property that is not required (`422 Validation failed:
  Default value must be empty`, verified against the GitHub REST API on
  2026-12-05). `validate`, the schema and the org module refuse it.
- A custom property's `value_type` cannot change on GitHub (`422 Unable to
  save '<name>'. Value type cannot be changed.`, with or without repository
  values; verified against the GitHub REST API on 2026-12-05), and the
  provider would plan the change in place. So an org plan replaces every
  definition whose `value_type` in `org/custom-properties.yaml` differs from
  the live one (`tofu plan -replace`): the delete clears that property's
  value on every repository until the repo stacks, applied after the org
  stack, set them again under the new type (their values are replaced too,
  as `property_type` cannot change in place). The plan is unsafe
  (`replace`).
- Archived repositories keep their custom property values managed: GitHub
  accepts value writes on an archived repository (verified against the
  GitHub REST API on 2026-12-05).
- Opted in, repository values are authoritative and git is the source of
  truth. A live value of a property `org/custom-properties.yaml` defines
  that neither the repo file nor `defaults.yaml` sets, and that the repo
  stack's state does not hold, is cleared: the repo plan adds it to the API
  step, which after the OpenTofu apply sends one `PATCH
  /repos/{owner}/{repo}/properties/values` with `"value": null` for every
  such property and reads the values back (a value left is an interrupted
  apply, exit 75; a value equal to the property's `default_value` on
  GitHub counts as cleared, as GitHub falls back to a required property's
  default). Apply refuses a stale clear, telling to plan again: one of a
  property the YAML now sets, and, read before any write of the step, one
  whose live value changed since plan; a value already gone is left out of
  the request. The plan text lists each as `- custom_properties.<name>:
  <live> -> (cleared)`, the summary counts it in ` api-changes=<n>`,
  `changes.txt` (and so the plan digest) has a line for it, and
  `--classify` marks it `property-cleared`. A value the state holds that
  the YAML dropped is a planned delete instead (`delete`), never cleared
  twice. GitHub cannot clear the value of a required property: a live value
  equal to its `default_value` is accepted, and any other fails the repo
  plan before OpenTofu runs (`live values of required custom properties not
  in the repo file or defaults.yaml: <name>=<value>`): set it in YAML.
  Enterprise-level properties' values are never touched. A property deleted
  between plan and apply makes GitHub refuse the clear with `422`; the step
  then reads the values back and counts the clear as done only when none of
  its properties has a value left, and fails otherwise. GitHub refuses
  such a request whole (`422 Unexpected property`, verified on
  2026-12-05), so the other clears are retried by the next plan.
- A `true_false` or `multi_select` custom property cannot have a
  `default_value`, and so cannot be `required: true` (GitHub needs a
  default for a required property); `validate`, the schema and the org
  module refuse both. The provider (integrations/github v6.13.0) reads the
  default back through go-github's `DefaultValueString`, which is empty
  for every type but `string`, `single_select` and `url`, so such a
  default would plan an update on every run. For a `true_false` with a
  default, use `single_select` with `allowed_values: ["true", "false"]`;
  for a `multi_select`, leave the default out (or use `single_select` if
  one value is enough). The restriction lifts once the provider reads
  these defaults back.

## Organization rulesets

- Organization rulesets are opt-in by the same rule: a config repo is opted
  in while `org/rulesets.yaml` exists (schema `org-rulesets`), and `plan`
  uses the same rule. The file maps a ruleset name to a `branch` or `tag`
  ruleset in the repository ruleset contract (`target`, `enforcement`,
  `include`, `exclude`, `bypass`, `rules`, without
  `update_allows_fetch_and_merge`) plus the required `repositories`: exactly
  one of `properties` (`include` and `exclude`, each an ordered list of
  `{name, values}`: a property `org/custom-properties.yaml` defines and the
  values to match, sent to GitHub in that order; `validate` refuses an
  undefined property, a property listed twice in one list, a value outside
  a select property's `allowed_values` and a missing
  `org/custom-properties.yaml`) or `names` (`include` and `exclude`
  patterns, `protected`). GitHub keeps the order sent (verified against the
  GitHub REST API on 2026-12-05) and `export` writes GitHub's order, so
  adoption plans no reorder; a list reordered by hand plans one, which
  `--classify` judges safe. Kind `user` refuses the file. Once it exists it
  is authoritative over the rulesets github-yaml can manage: a live
  `branch` or `tag` org ruleset that is in neither the file nor the state
  fails the org plan (`live org rulesets not in org/rulesets.yaml and not
  managed in state`). Push rulesets, enterprise-level rulesets and a
  ruleset github-yaml cannot manage are never listed, imported or changed,
  and `export --org` reports each in `unsupported.txt`. Cannot manage
  means: one selecting repositories by ID, by a system property, by a
  property `org/custom-properties.yaml` cannot hold (not an
  organization-level definition, a value outside its `allowed_values`, or
  no `org/custom-properties.yaml`) or by no repository condition; one with
  a bypass actor type the schema does not take (`User`); one with a
  `required_status_checks` rule without checks; and one with a rule
  provider v6.13.0 cannot keep in state (`merge_queue`,
  `required_deployments`, an `update` rule with
  `update_allows_fetch_and_merge`, or a rule type its org ruleset schema has
  no field for, such as `code_quality`), which any in-place update would
  delete on GitHub (`org ruleset <name>: <rule> (not managed: provider
  v6.13.0 cannot keep it; the whole ruleset is left unmanaged)`). A name in
  the file equal, ignoring case, to one of these unmanaged rulesets fails
  the org plan before OpenTofu runs (`rulesets '<name>': a live org ruleset
  '<live>' exists that github-yaml does not manage (<reason>); rename this
  one or remove that one on GitHub`). Opted in, `export --org` always
  writes the file (`{}` without a ruleset) and reports each live rule or
  rule parameter the contract has no key for (`org ruleset <name>: <rule>
  (not managed)`; the module leaves those as GitHub has them). Not opted
  in, nothing reads org rulesets in full and `export --org` only counts
  them, as before (`org: org rulesets: <n> (not managed)`). Adoption (an
  `export --org` with no `org/org.yaml` yet) writes the file when the
  organization has a `branch` or `tag` ruleset, which opts it in. To opt in
  later, create the file (`{}` is enough) and run `task accept-org`. GitHub
  requires org ruleset names to be unique ignoring case (verified against
  the GitHub REST API on 2026-12-05: 422 `Name must be unique`): two names
  in the file that differ only in case fail the org plan, and so does a
  name that differs from a live ruleset's only in case (use the live
  spelling). A property condition must spell each property name exactly as
  `org/custom-properties.yaml` does: GitHub matches it exactly (verified
  against the GitHub REST API on 2026-12-05: 422 `Invalid property
  'PROJECT' with source 'custom'`), and `validate` refuses another case.

## Actions OIDC claims

- Actions OIDC claims (orgs only) are opt-in per key of `org/org.yaml`
  `oidc`; `plan` and `export` use the same rule. A key that is absent is
  not managed: neither read nor changed. A present one is authoritative.
  Removing a key stops managing it and changes nothing on GitHub: removing
  `subject_claims` forgets the template from state, and removing
  `custom_properties` leaves the live inclusions as they are:

  ```yaml
  oidc:
    custom_properties: [tier, project]          # repo_property_<name> claims
    subject_claims: [repo, repo_property_tier]  # the org's sub claim template
  ```

  `custom_properties` is the organization's OIDC custom property inclusion
  list: each property is put in every Actions OIDC token of the org as a
  `repo_property_<name>` claim, which cloud trust policies (AWS, Azure,
  GCP) can match on. Provider v6.13.0 has no resource for it, so the org
  stack's API step manages it, as the repo stacks' API step manages
  `community`: the org plan reads the live list after the OpenTofu plan and
  saves the adds and deletes in `.plans/api/org.json`, bound to the hash of
  `org.tfplan`; after the OpenTofu apply the step sends `POST
  /orgs/{org}/actions/oidc/customization/properties/repo` for each add and
  `DELETE …/repo/{name}` for each delete, then reads the list back (a
  failure after the first write is an interrupted apply, exit 75). The plan
  text lists each as `+ oidc.custom_properties.<name>` or `-
  oidc.custom_properties.<name>`, the summary counts them in `
  api-changes=<n>`, `changes.txt` (and so the plan digest) has a line for
  each, and `apply-all` applies an org stack whose OpenTofu plan says `No
  changes.` but whose API step has changes. `[]` removes every
  organization inclusion. Every name must be defined in
  `org/custom-properties.yaml`, spelled as there, and listed once
  (`validate`; a missing file is refused). GitHub matches inclusion names
  case-insensitively (verified against the GitHub REST API on 2026-12-05:
  including a name already included, in any case, returns 422 `Custom
  property name has already been taken`), so a live inclusion spelled in
  another case is no change. Deleting a property definition does not remove
  its inclusion on GitHub (verified on 2026-12-05): remove the name from
  `oidc.custom_properties` in the same change (`validate` makes you), and
  the step deletes the inclusion after the OpenTofu apply deleted the
  definition; a live inclusion whose definition is already gone is not in
  the YAML, so the plan deletes it. Enterprise-level inclusions are never
  changed: one the YAML names counts as included, and export reports them.
  An organization inclusion of a property defined at the enterprise level
  (`GET /orgs/{org}/properties/schema` lists it with `source_type`
  `enterprise`) is not dangling either: the YAML cannot name it
  (`validate` wants a definition in `org/custom-properties.yaml`), the
  plan never deletes it, and export reports it as `org oidc custom
  property <name>: enterprise-level (not managed)`. Only an inclusion whose
  property exists nowhere is deleted.
  A step write that finds its change already made (422 on an add, 404 on a
  delete) is done when the read-back agrees.

  `subject_claims` is the organization's OIDC subject (`sub`) claim
  template, in order:
  `github_actions_organization_oidc_subject_claim_customization_template`
  with `include_claim_keys`. A live template is imported (ID: the org
  login); GitHub answers 404 when the org has none (verified against the
  GitHub REST API on 2026-12-05), and the plan creates it. Removing the key
  forgets the resource: the org stack plans in a copy of its root whose
  module has no `oidc.tf` and whose `removed` block (`destroy = false`)
  drops the template from state, so GitHub keeps the template as it is.
  The plan never runs the provider's delete, which would set the template
  to `repo, context` and change `sub` for every repository. Keys take only
  letters, digits and underscores, are listed once, and a
  `repo_property_<name>` key must name a property `oidc.custom_properties`
  includes (`validate`); a property included only at the enterprise level
  is not supported in `subject_claims` yet (`validate` cannot see GitHub's
  enterprise inclusions, so it refuses the key). `use_immutable_subject`
  is not managed; export reports it when `true`, and whether the
  provider's write changes it is not verified.

  `--classify` marks a removal from the inclusion list and any create,
  update or delete of the subject template `oidc-claims-changed` (trust
  policies match on these claims; a create replaces GitHub's default `sub`
  for every repository of the org); an addition to the list is safe, and
  forgetting the template (the key removed) is `forget`. Opted in to a
  key, `export --org` always writes it (the list from GitHub, as `[]` when
  empty; the template from GitHub, or the committed value, reported, when
  GitHub has none, which the plan then creates) and `export --check`
  compares it; a read error fails the export. Both because an
  `org/org.yaml` without the key would opt out. An inclusion whose
  definition is gone is left out and reported (the plan removes it).
  Adoption (an `export --org` with no `org/org.yaml` yet) writes each key
  only when it adopts something with no change to plan: a non-empty list
  in which every name has an organization-level definition, and a template
  whose `repo_property_<name>` keys name included properties; anything
  else is reported and stays unmanaged. Not opted in, nothing reads the
  OIDC settings and `unsupported.txt` has no line for them: a line there
  would change `export --check-unsupported` for every config repo of an
  org that has them. Kind `user` refuses `oidc`. Out of scope: the
  per-repository subject template and the enterprise inclusion list.
