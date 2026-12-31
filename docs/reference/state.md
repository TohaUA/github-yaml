# State

Where the OpenTofu state of each stack lives, how it is encrypted, and how
`rename` and `forget` move it. The name of each stack's state file is in the
README's [Configuration](../../README.md#configuration).

## State in git

With `state.mode: git`, each stack's state is a file on a branch of a git
repository; there is no backend service.

- Location, from the environment: `GITHUB_YAML_STATE_REPO` (owner/name;
  unset means the config repository itself, from `GITHUB_REPOSITORY` or the
  `origin` remote), `GITHUB_YAML_STATE_BRANCH` (default `tfstate`) and
  `GITHUB_YAML_STATE_PATH` (default `.`). The scaffolded workflows set
  neither, so an override reaches CI only when both workflows set it too
  (the key rotation's history purge pushes to the same
  `GITHUB_YAML_STATE_BRANCH`). In every scope the state repository must be
  private: one whose live visibility is public, or that the token cannot
  read, is refused. A `public` config repo requires
  `GITHUB_YAML_STATE_REPO` and refuses one that is the config repository,
  and refuses to run when it cannot tell the config repository
  (no `GITHUB_REPOSITORY` and no parsable `origin` remote); no error prints
  its name. Every push, `state push` included, checks the state repository
  first.
- Before `init` the engine clones the branch into the git-ignored `.state/`
  (mode `0700`); a missing branch is started as an orphan with a README and a
  `.gitignore`, pushed with the first state write. Git runs quiet with no credential helper, and the token from
  `GITHUB_TOKEN` reaches it only as an HTTP header in its environment.
- A command that wrote state commits only the `*.tfstate` files it changed
  (and, in scope `public`, `unsupported.txt`) in one `state: <stacks>
  (<config-repo>@<sha>)` commit, on success and on failure, then pushes,
  rebasing and retrying up to 3 times on a non-fast-forward. It never
  force-pushes. A conflict on the same file is `state moved`; a failed push
  is `state not pushed`, and `state push` pushes the kept commit later.
- `plan` records each stack's state blob in `.plans/state-blobs.json`;
  `apply` and `apply-all` refuse a stack whose state file changed since
  (`state moved since plan: repos/<r>`) before any write.
- Locking is the CI concurrency group `state` plus that check. OpenTofu's
  local lock on a state file is held only while its process runs.
  `--lock-timeout` and `backend.lock` matter for S3 only.

## Encryption

Git mode always encrypts state and plans; S3 mode does when
`GITHUB_YAML_STATE_KEY` is set, and on S3 it can be set only before the
first apply. Encryption is enforced with no `unencrypted` fallback method,
so OpenTofu refuses S3 state already written in plaintext and every plan
fails until the key is unset: there is no plaintext-to-encrypted migration,
and an S3 config repo that has applied without the key (every v0.1 one)
leaves it unset. The key is `<key-id>:<passphrase>` (`key-id`
matches `^[a-z][a-z0-9-]{0,31}$`: a lower-case letter first, since OpenTofu reads it as an identifier; the passphrase has at least 32 characters and
holds neither `${` nor `%{`, which OpenTofu would read as a template). The
engine builds `TF_ENCRYPTION` from it for every `tofu` child, with `pbkdf2`
key derivation and `aes_gcm`, `enforced = true` for state and plan, and the
key provider and method named after `key-id`. No key material is in any file
or argument. A malformed key fails with `state key: …` before any OpenTofu
call; a wrong one with "cannot decrypt state with key `<id>`". The
passphrase is never printed.

`rekey` rotates the key: with `GITHUB_YAML_STATE_KEY_NEXT` primary and the
current key as fallback it pulls each `*.tfstate` (stacks and `forgotten/`)
and pushes it back with the serial raised by one, then reopens every file
with the next key alone; one `state: rekey` commit. A state file another
run pushed during the rekey was not rekeyed: `rekey` then fails after its
push, and is run again. It refuses a next key
with the current key's id, and a `.state/` clone that holds commits the
remote lacks (run `state push` first). The owner then makes the next key the current
one. If `failed` is not 0, the files that did rekey are already pushed: do not
swap the keys; fix the cause and run `rekey` again until `failed=0` (it reads
with the next key first and falls back to the current one).

## State moves

`rename` and `forget` move state only through OpenTofu: `tofu state
pull` / `state push` from a throwaway root that holds only the backend (S3,
or in git mode the local backend on the state clone, encrypted with the
state key). Plaintext copies live only in a `0700` temporary directory
removed when the command ends. In git mode both commit and push the state
files they wrote, like any state write.
They refuse to push onto a key that holds managed resources and pull each
write back to check it. After a verified copy, the source object is
**emptied**: a state with no resources, the same lineage and a higher serial
is pushed over it.

- `rename` copies the state to the new key and empties the old one, so a
  revived `repos/<from>.yaml` cannot give two stacks one repository. It then
  `git mv`s `repos/<from>.yaml` and writes and
  stages the marker `renamed/<from>.yaml` (`to: <name>`, `renamed_on:
  <YYYY-MM-DD>`; plain YAML without a `$schema` header, like `forgotten/`).
  `changed` accepts a renamed repo file (`R… repos/a.yaml repos/b.yaml`, or
  `D repos/a.yaml` with `A repos/b.yaml`) only
  when the same diff adds that marker with `to: b`; the result is stack `b`
  (plus the org for an organization). Without the marker a renamed repo file
  is an error. `validate` ignores `renamed/` and `forgotten/`. A
  `dependabot/<from>.yaml` moves with `git mv` to `dependabot/<to>.yaml`.
  `rename` refuses, changing nothing, inside a git work tree when that file
  is untracked (`git add` it first), when `dependabot-policy.yaml` has a
  `repositories.<from>` or `repositories.<to>` entry, or when a different
  file is already at the target.
- A state that holds `github_repository_pages`,
  `github_repository_vulnerability_alerts` (every repository that is not
  archived) or `github_repository_dependabot_security_updates` is renamed
  on GitHub first. Their `repository` is ForceNew in provider 6.13.0 and
  never refreshed, so `rename` rewrites it
  to the new name, and the next plan reads them by that name. `rename`
  therefore first checks that `GET /repos/<owner>/<to>` answers under the
  owner with the repository ID in state, and refuses, changing nothing,
  when it does not (a 404 means: rename on GitHub, then run `rename`). A
  state without any of them may still be moved first and renamed on
  GitHub by the next plan.
- With `state.mode: git` on a case-insensitive disk (macOS by default), a
  case-only rename (`--from demo --to Demo`) is refused before any state is
  read: both keys are one file in `.state/`. Run it from a checkout on a
  case-sensitive disk.
- A rename is not entirely in place on GitHub: in provider 6.13.0
  `github_repository_deploy_key` and
  `github_repository_dependabot_security_updates` are ForceNew on the
  repository name, so the first plan after a rename replaces them. The effect
  is transient: Dependabot security updates are briefly toggled off and on,
  and deploy keys are re-created with new IDs (same keys). A mitigation is
  deferred to a later release.
- `forget` first needs GitHub to show the repository gone: `GET
  /repos/<owner>/<repo>` and `GET /repositories/<id>` (the ID from the state)
  must each be 404 or resolve to another owner; a state without a repository
  ID is refused. One case has no ID to check: a create that GitHub carried
  out, but whose apply failed before the repository was read back, leaves
  it tainted in state with no repository ID (in provider 6.13.0 the
  resource ID is set to the name right after the create call, and
  `repo_id` only when the repository is read back). Such a state is
  refused by default, because only the name can be checked and a token
  that cannot see a private repository also gets 404 for it.
  `--tainted-no-id` accepts it when every instance of the repository in
  state is tainted and has no ID: the name must still be 404 or resolve to
  another owner. The flag does not apply to a state that is not tainted,
  and `--reason moved` refuses it. It then copies the state to
  `<prefix>/forgotten/<repo>-<date>.tfstate` and empties the original. The
  tombstone `forgotten/<repo>.yaml` records `forgotten_on`, `reason`,
  `new_location`, `state_key` (the copy) and `original_key` (the emptied
  object). `repos/<repo>.yaml`, its plan and its `unsupported.txt` lines are
  removed, and so is `dependabot/<repo>.yaml`, whose deletion is staged with
  `git rm --cached` inside a work tree. A legacy `repositories.<repo>` entry in
  `dependabot-policy.yaml` is left alone.

- `forget --reason moved` is for a repository whose visibility was flipped
  out of this config repo's `repos.visibility`: instead of the two "gone"
  checks, the repository must still resolve under this owner with a live
  visibility outside the scope (it is refused in scope `all`). In scope
  `public` it writes no tombstone and no `forgotten/` state copy.

Original state objects are emptied, never deleted. Deleting an emptied
object from the bucket (or file from the state branch) is a manual step for
the operator.

Deleting `repos/<name>.yaml` by hand does not retire a repository: nothing
would manage it any more, and its state would stay behind unseen. With
`state.mode: git`, `plan-all` (whatever `--only` names) and `plan --repo
<name>` therefore fail before planning anything when `.state/` holds a
`repos/<name>.tfstate` with a managed resource and no repo file names it
(compared case-insensitively): `repos/<name>: state exists but
repos/<name>.yaml is gone; restore the file, then: …` with the way on
(`archived: true`, `rename` or `forget`; both start from the repo file).
The states `rename` and `forget` empty, and states with only data sources,
pass. A state that cannot be read fails the run as well. With
`state.mode: s3` there is no such check: the engine reaches the bucket only
through OpenTofu's backend, which cannot list keys.
