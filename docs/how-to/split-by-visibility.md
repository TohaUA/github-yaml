# Split public and private repositories

One owner can use two config repositories: a public one that shows how the
public repositories are configured, and a private one for the rest. With one
config repository for everything (`repos.visibility: all`, the default), you
do not need this page.

## How the split works

`repos.visibility: public` or `private` splits one owner over two config
repos. `validate` refuses a repo file whose effective visibility is outside
the scope, and listing, export, adoption and preflight skip out-of-scope
repositories. A `public` config repo lists repositories with
`/users/{owner}/repos`, so private names are never fetched, prints counts
instead of out-of-scope names, keeps `unsupported.txt` in the state
repository, and forces `--log summary` when `CI=true`. Flipping a
repository's visibility moves it between the two
([below](#change-a-repositorys-visibility)).

## Create the public config repository

```sh
go run github.com/TohaUA/github-yaml/cmd/github-yaml@latest init \
  --owner <login> --kind user --visibility public --dir public-config
```

The state goes to a separate private repository, which must exist before the
first run. Name it in the `GITHUB_YAML_STATE_REPO` line of `op.env`, an
`op://` reference. For CI, see
[Set up CI](set-up-ci.md#with-reposvisibility-public).

Create the private one the same way with `--visibility private`. It keeps its
state on its own `tfstate` branch.

## Change a repository's visibility

With `repos.visibility: all` this is an ordinary
[setting change](repositories.md#change-a-setting) of `visibility`.

With two config repositories, change it on GitHub, then move the repository
from the source config repository to the target:

1. Change the visibility:

   ```sh
   gh repo edit <owner>/web --visibility <public|private> --accept-visibility-change-consequences
   ```

2. In the target config repository, adopt it:

   ```sh
   task adopt-repo -- web               # imports only
   # read the plan
   task -x apply -- --repo web
   ```

3. Still in the target, carry over the Dependabot settings, which adoption
   does not: copy `dependabot.ecosystems` from the source `repos/web.yaml`,
   and `dependabot/web.yaml` if there is one. Then:

   ```sh
   task plan -- --repo web              # apply it if it shows a Dependabot change
   git add repos/web.yaml && { test ! -e dependabot/web.yaml || git add dependabot/web.yaml; } && { test ! -e unsupported.txt || git add unsupported.txt; } && git commit -m "repos: adopt web"
   ```

4. In the source config repository, let it go:

   ```sh
   task forget -- --repo web --reason moved
   git add -A repos && { test ! -e forgotten || git add -A forgotten; } && { test ! -e unsupported.txt || git add unsupported.txt; } && { test ! -e dependabot || git add -A dependabot; } && git commit -m "repos: web moved to the other config repo"
   ```

5. Run `task verify` in both.

`--reason moved` checks that the repository's visibility is outside the
source's scope, not that it is gone. A public config repository records
nothing about a repository that left.
