# Set up CI

Turn on GitHub Actions for a config repository: a plan on every pull request,
an apply on `main`, and a daily check for drift. How it all works is in
[CI for config repositories](../ci.md).

## Before you start

- The config repository uses state mode git (what `init` writes) and is
  pushed to GitHub. With S3 state there is no CI.
- `task verify` passes locally, so the first run has nothing to apply.
- The GitHub plan allows environments in that repository. For a private one
  that means GitHub Pro or Team
  ([Managing environments for deployment](https://docs.github.com/en/actions/how-tos/deploy/configure-and-manage-deployments/manage-environments)).
- For a user, the config repository has no collaborator besides the owner.
  For an organization, only organization owners can write to it. The runs
  check this and fail otherwise.

Once the workflows are on `main`, every push starts a run. It fails and names
the secret it misses, which is expected until you finish the steps below.

Then follow the part for your account: [a user](#user-account) or
[an organization](#organization).

## User account

`init` has already written the workflows.

1. **Create two fine-grained personal access tokens**, one to read and one to
   write, with the permissions in [Tokens](../ci.md#tokens). Select every
   repository you manage, and the repository that holds the state. The read
   token needs Contents read and write too: GitHub shows merge settings only
   to such a token.

2. **Create the environment `apply`** (Settings, Environments), deployable
   from `main` only.

3. **Store the secrets.** `gh` prompts for each value:

   ```sh
   gh secret set GHYAML_READ_TOKEN
   gh secret set GHYAML_STATE_KEY
   gh secret set GHYAML_WRITE_TOKEN --env apply
   ```

   `GHYAML_STATE_KEY` is the value `GITHUB_YAML_STATE_KEY` has in `op.env`.
   Keep the write token out of the repository secrets: those reach pull
   request runs.

4. **Allow the adopt workflow to open pull requests:** Settings, Actions,
   General, "Allow GitHub Actions to create and approve pull requests".
   Without it the run prints a link to open the pull request yourself.

5. **Check the installed GitHub Apps.** None may have write access to
   Contents or Workflows on the config repository or the state repository.
   The runs cannot see Apps, so this check is yours.

### With `repos.visibility: public`

Two more things, because the config repository may be public:

- The state lives in a separate private repository. Store its `owner/name`:

  ```sh
  gh secret set GHYAML_STATE_REPO
  ```

- Once the config repository itself is public, unsafe plans and key rotations
  run in a second environment, and runs fail until it exists. Create
  `apply-review` right after you make the repository public, deployable from
  `main` only, with yourself as required reviewer. (GitHub Free, Pro and Team
  offer required reviewers only in public repositories.) Leave "Prevent
  self-review" off, or you can never approve. It needs the write token as well:

  ```sh
  gh secret set GHYAML_WRITE_TOKEN --env apply-review
  ```

## Organization

An organization uses two GitHub Apps instead of tokens. Its config repository
must be private or internal, and `repos.visibility` must be `private` or
`all`.

1. **Turn the workflows on.** Set the runner in `github-yaml.yaml`:

   ```yaml
   ci:
     runner: ubuntu-latest   # or the label of a self-hosted runner set
   ```

   Then render the workflows, commit and push:

   ```sh
   go tool github-yaml upgrade
   ```

   `init --runner <label>` does the same for a new config repository.

2. **Create a read App and a write App** with the permissions in
   [Organizations](../ci.md#organizations). Install the read App on all
   repositories. Install the write App on every repository you manage, the
   config repository included.

3. **Create the environment `apply`** (Settings, Environments), deployable
   from `main` only.

4. **Store the secrets.** `gh` prompts for each value:

   ```sh
   gh secret set GHYAML_READ_APP_CLIENT_ID
   gh secret set GHYAML_READ_APP_KEY < read-app.private-key.pem
   gh secret set GHYAML_STATE_KEY
   gh secret set GHYAML_BILLING_EMAIL
   gh secret set GHYAML_WRITE_APP_CLIENT_ID --env apply
   gh secret set GHYAML_WRITE_APP_KEY --env apply < write-app.private-key.pem
   ```

   The client ID starts with `Iv23` and is on the App's settings page. It is
   not the numeric App ID. Delete the key files afterwards.

5. **Protect `main`** with a ruleset that requires a pull request, with no
   bypass.

6. **Allow the adopt workflow to open pull requests**, as in step 4 of
   [User account](#user-account).

## Check that it works

```sh
gh workflow run github-as-code.yml --ref main
gh run watch
```

The run should plan every stack and end with `changes=false`. From then on:

- a pull request shows its plan;
- merging it applies a safe plan;
- an unsafe plan waits, and the run prints the command that applies it
  ([Gating](../ci.md#gating));
- the daily run fails when GitHub differs from the YAML.

## Options

Each is a key under `ci:` in `github-yaml.yaml`. Run `go tool github-yaml
upgrade` after changing one, and commit both files together.

| Key | Does |
|---|---|
| `ci.unsafe: auto` | applies unsafe plans on merge too. Read [what that means](../ci.md#unsafe-plans-applied-on-merge-ciunsafe-auto) first |
| `ci.engine_updates: updatecli` | opens each engine upgrade as one pull request ([Engine updates](../ci.md#engine-updates)) |
| `ci.watch` | makes the daily run fail when GitHub has disabled one of the listed workflows ([Drift](../ci.md#drift-and-disabled-schedules)) |
| `ci.dependabot_apps` | gives the Dependabot step its own Apps ([Dependabot](../dependabot.md#github-apps-for-the-dependabot-step)) |
