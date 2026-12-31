# Rotate credentials

Replace the GitHub tokens before they expire, and the key that encrypts the
state once a year or after a leak.

## GitHub tokens of a user

`task verify` warns 30 days before a token expires and fails from 14 days.

1. Regenerate the token on GitHub with the same permissions
   ([Tokens](../ci.md#tokens)) and the same repository selection.
2. Store the write token in the 1Password field that the `GITHUB_TOKEN` line
   of `op.env` names. `op.env` itself does not change.
3. With CI, store both there too. `gh` prompts for each value:

   ```sh
   gh secret set GHYAML_READ_TOKEN
   gh secret set GHYAML_WRITE_TOKEN --env apply
   gh secret set GHYAML_WRITE_TOKEN --env apply-review   # only with repos.visibility: public
   ```

4. Check both:

   ```sh
   task verify                          # the write token: no expiry warning
   gh workflow run github-as-code.yml   # with CI, the read token: the plan job passes
   ```

## Credentials of an organization

The GitHub Apps do not expire. The expiry check looks at your own `gh` token.
Renew it with `gh auth login`, or regenerate the token `gh` uses, with
`repo`, `read:org` and `admin:org_hook`, plus `admin:org` to export
repositories. A fine-grained token needs Contents read and write on the config
repository, which holds the state. Then run `task verify`.

To replace an App's private key, generate a new one on the App's settings
page. Store it where the old one is, in 1Password for `op.env` and in the
`GHYAML_*_APP_KEY` secret for CI. The write App's key belongs in the
environment `apply` only, never in the repository secrets:

```sh
gh secret set GHYAML_READ_APP_KEY < read-app.private-key.pem
gh secret set GHYAML_WRITE_APP_KEY --env apply < write-app.private-key.pem
```

Then delete the key files, and delete the old key on that page.

## The state key

For state in git. The key is `<key-id>:<passphrase>`; its rules are in
[Encryption](../reference/state.md#encryption). From the moment the rotation
has pushed until you finish step 3, every other run fails with `cannot
decrypt state`. So do step 3 right away.

1. Create the next key in 1Password, with a new key ID. For example, take the
   passphrase from `openssl rand -base64 33`.

2. Rotate. In CI:

   ```sh
   gh secret set GHYAML_STATE_KEY_NEXT
   gh workflow run rotate-state-key.yml
   ```

   Or locally: uncomment `GITHUB_YAML_STATE_KEY_NEXT` in `op.env`, then

   ```sh
   task -x rekey
   ```

   It prints `rekeyed=<n> failed=<n>`. **Go on only when `failed=0`.**
   Otherwise fix the cause and run it again: the files that were rotated
   already open with the next key.

3. Make the next key the current one, in 1Password for `op.env` (and comment
   out `GITHUB_YAML_STATE_KEY_NEXT` again), and in CI:

   ```sh
   gh secret set GHYAML_STATE_KEY       # the next key
   gh secret delete GHYAML_STATE_KEY_NEXT
   ```

4. Run `task verify`.

5. Keep the old key: old commits of the state branch need it. Note the date
   of the rotation.

A local `rekey` refuses to start while `.state/` holds commits that were not
pushed. Run `task -x state-push` first.

## After a leak of the state key

Rotate the key as above, and also erase the old commits of the state branch,
which the leaked key can still read. This needs the CI workflow: without it
(an organization with no `ci.runner`) you can only rotate the key.

In step 2, set `GHYAML_STATE_KEY_NEXT` as shown, then run this instead of the
second command:

```sh
gh workflow run rotate-state-key.yml -f purge_history=true
```

This force-pushes the state branch, replacing its history with one commit.
If another run pushed state in the meantime it purges nothing and fails; run
it again. Then finish steps 3 to 5.

Afterwards, delete `.state/` in every local clone of the config repository,
since it still holds the old history. First check that nothing in it is
waiting to be pushed:

```sh
git -C .state status --short
git -C .state log --oneline "refs/remotes/origin/$(git -C .state symbolic-ref --short HEAD).."
```

Only if both print nothing, delete it:

```sh
rm -rf .state
```
