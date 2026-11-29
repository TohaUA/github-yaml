# OpenTofu spike findings

Spike for the OpenTofu port (plan Task 1; design section 7, items 1–6). Run
on 2026-11-28 on darwin_arm64 against an unchanged copy of this repository
and throwaway roots under `$SCRATCH/spike/` (not committed). Later tasks cite
the sections below as `S<n>`.

| Item | Question | Verdict |
|---|---|---|
| S1 | `import` blocks (with `for_each`) work, and the existing suites that exercise them pass | **no** (plan/apply: yes; `tofu test`: crash) |
| S1b | an `import` whose address is already in state is skipped | yes |
| S2 | `removed { lifecycle { destroy = false } }` for a resource the root omits | (a) no, (b) yes |
| S3 | `check` blocks behave as under Terraform 1.17.2 | yes (suites need two edits, see S3) |
| S4 | `state pull` / `state push` under `enforced = true` | yes |
| S5 | rewrite state with a new key, no resource change | yes (all three mechanisms) |
| S6 | `integrations/github` 6.13.0 from the OpenTofu registry | yes (lock files must be regenerated) |

Conventions in the commands below:
- `$T` is the OpenTofu 1.13.9 binary from the release tarball (Version).
- `TF_ENCRYPTION` is built with `jq` from a passphrase made by
  `openssl rand -base64 33` (44 characters) in the same shell. No passphrase
  is printed or stored.
- Every throwaway root uses `backend "local" { path = "<abs path>" }`.

## Version

- Release list: `gh release list -R opentofu/opentofu --limit 20`. Newest
  release at least 14 days old on 2026-11-28: **v1.13.9**, published
  2026-11-05T19:09:38Z. (v1.13.10, 2026-11-23, is too new; v1.12.12 was
  published the same day on the older 1.12 line.)
- Install: `gh release download v1.13.9 -R opentofu/opentofu -p 'tofu_1.13.9_darwin_arm64.tar.gz' -p 'tofu_1.13.9_SHA256SUMS'`,
  then `grep 'darwin_arm64.tar.gz$' tofu_1.13.9_SHA256SUMS | shasum -a 256 -c -`
  → `tofu_1.13.9_darwin_arm64.tar.gz: OK`. (Homebrew's `opentofu` formula
  is 1.13.10, so the tarball was used.)
- `$T version -json` (exit 0):

  ```json
  {
    "terraform_version": "1.13.9",
    "platform": "darwin_arm64",
    "provider_selections": {}
  }
  ```

  The version field is **`terraform_version`**, the same field
  `CheckTerraformVersion` parses today. Task 2 keeps that JSON key.
- The `required_version` floor for Task 2: `>= 1.13`.

## S6: provider from the OpenTofu registry

Verdict: yes

Commands, in a copy of the repo:

```sh
TF_DATA_DIR=$(mktemp -d) $T -chdir=terraform/root/repo init -backend=false -input=false
```

Output excerpt (exit 0):

```
- Finding integrations/github versions matching "~> 6.11"...
- Installing integrations/github v6.13.0...
- Installed integrations/github v6.13.0 (signed, key ID 38027F80D7FD5FB2)
...
OpenTofu has made some changes to the provider dependency selections recorded
in the .terraform.lock.hcl file.
```

Lock file findings (both roots; their lock files are identical before and
after):
- The committed lock names `registry.terraform.io/integrations/github`.
  OpenTofu rewrites it to `registry.opentofu.org/integrations/github` and
  changes the header to `maintained automatically by "tofu init"`.
- The hashes are compatible: all 14 `zh:` hashes are unchanged, and the
  3 existing `h1:` hashes are kept. OpenTofu adds 10 more `h1:` hashes
  (13 `h1:` in all).
- The existing lock is **not** accepted as is.
  `init -backend=false -input=false -lockfile=readonly` exits 1:

  ```
  Error: Provider dependency changes detected

  Changes to the required provider dependencies were detected, but the lock
  file is read-only.
  ```

- Regeneration: `tofu providers lock -platform=darwin_arm64 -platform=linux_amd64`
  needs an `init` in the same `TF_DATA_DIR` first. Without one it fails with
  `Error: Module not installed`. After `init`, it prints
  `Success! OpenTofu has updated the lock file.` The file it writes is
  byte-identical to the one a plain `init` writes. A later
  `init -lockfile=readonly` exits 0.

Consequence (Task 2): regenerate both roots' `.terraform.lock.hcl` with
`init` followed by `providers lock -platform=darwin_arm64 -platform=linux_amd64`,
in one `TF_DATA_DIR`. Module lock files stay git-ignored.

## S1: import blocks (`for_each`) and the existing suites

Verdict: no

Import blocks behave correctly in a real plan and apply (S1b root, local
backend, encryption enforced). `tofu test` cannot run either root, because
both contain `import` blocks. This is the "no".

Real plan and apply (`hashicorp/random` 3.9.1, two new addresses
`random_id.many["a"]`/`["b"]` with
`import { for_each = { a = "AAAA", b = "BBBB" } to = random_id.many[each.key] id = each.value }`):

```
$ tofu plan -detailed-exitcode
  # random_id.many["a"] will be imported
  # random_id.many["b"] will be imported
Plan: 2 to import, 0 to add, 0 to change, 0 to destroy.          (exit 2)
$ tofu apply -auto-approve
Apply complete! Resources: 2 imported, 0 added, 0 changed, 0 destroyed.
$ tofu plan -detailed-exitcode        (same import blocks, now in state)
No changes. Your infrastructure matches the configuration.       (exit 0)
```

The suites: the full check's loop on an unchanged copy
(`GITHUB_APP_ID=1 GITHUB_APP_INSTALLATION_ID=1 GITHUB_APP_PEM_FILE=dummy`):

| Dir | Expected | `tofu test` result |
|---|---|---|
| `terraform/modules/repository/` | 9+21 | `Success! 30 passed, 0 failed.` |
| `terraform/modules/organization/` | 22 | `Failure! 4 passed, 1 failed, 17 skipped.` (exit 1, see S3) |
| `terraform/root/repo/` | 20+4 | **crash**, exit 11, no run result |
| `terraform/root/org/` | 11+5 | **crash**, exit 11, no run result |

Root crash, verbatim. It is the same in each test file, with or without
`override_resource` on the import target:

```
!!!!!!!!!!!!!!!!!!!!!!!!!!! OPENTOFU CRASH !!!!!!!!!!!!!!!!!!!!!!!!!!!!
...
Walking vertex module.repository.github_repository.this - *tofu.NodePlannableResourceInstance

Importing is not supported in testing context. providerForTest must not be used to call ImportResourceState
...
github.com/opentofu/opentofu/internal/tofu.providerForTest.ImportResourceState(...)
	github.com/opentofu/opentofu/internal/tofu/provider_for_test_framework.go:167
github.com/opentofu/opentofu/internal/tofu.(*NodePlannableResourceInstance).importState(...)
	github.com/opentofu/opentofu/internal/tofu/node_resource_plan_instance.go:582 +0x2b0
```

The org root fails the same way, at
`Walking vertex module.organization.github_membership.this["jdoe"]`. The
crash is the same on 1.13.10 (Homebrew), checked on
`terraform/root/repo -filter=tests/load.tftest.hcl`. It is upstream
[opentofu/opentofu#4776](https://github.com/opentofu/opentofu/issues/4776),
"tofu test crashes when a module with an import block is tested against
mock_provider". Status: open, labels `enhancement`, `accepted`, `core-team`,
read 2026-11-28. Maintainers said import blocks were not meant to be
supported by the testing functionality yet, and plan to let
`override_resource` supply the imported object. No fixed release exists.

Diagnostic: the import blocks are the only blocker. In a scratch copy, only
the top-level `import { … }` blocks were stripped from `imports.tf` (its
locals kept), with
`perl -0pi -e 's/^import\s*(\{(?:[^{}]++|(?1))*\})\n?//mg' imports.tf`. Then
every root run passes:

```
terraform/root/repo: Success! 24 passed, 0 failed.   (exit 0)
terraform/root/org:  Success! 16 passed, 0 failed.   (exit 0)
```

That copy no longer exercises the import blocks themselves. Under Terraform
1.17.2, mock providers execute them (see the header of
`terraform/root/repo/tests/load.tftest.hcl`).

Consequence: **Task 2 Step 4 ("Run the full check with `tofu`: all pass")
cannot pass on 1.13.9 as written, and the plan has no fallback for this.**
The owner must choose before Task 2 starts. Options seen, none chosen here:
1. Keep running the root suites under Terraform 1.17.2 (the roots stay
   HCL-compatible) and the module suites under `tofu`, until #4776 ships.
2. Make the engine generate the `import` blocks into the temp root (as H9
   already does for `backend.tf`). The embedded roots then hold none, the
   root suites run under `tofu`, and import generation is tested in Go.
3. Wait for an OpenTofu release that fixes #4776.

Stripping the blocks only for the test run would weaken the check without
saying so, so it is not offered.

## S1b: an import whose address is already in state is skipped

Verdict: yes

`random_id` import support was confirmed first in the provider's docs
(`hashicorp/terraform-provider-random` `docs/resources/id.md`, "Import is
supported … using the b64_url"). Version 3.9.1 (released 2026-09-11) was
installed from the OpenTofu registry, `signed, key ID 0C0AF313E5FD9F80`.

```sh
# root: resource "random_id" "this" { byte_length = 4 }, local backend,
# TF_ENCRYPTION = pbkdf2 "k1" + aes_gcm "k1", enforced for state and plan
$T init -input=false && $T apply -auto-approve
#   random_id.this: Creation complete after 0s [id=OBGgJA]
# add: import { to = random_id.this  id = "p-9hUg" }   (a different ID)
$T plan -input=false -detailed-exitcode
```

```
No changes. Your infrastructure matches the configuration.
plan exit=0
```

Same as Terraform 1.17.2 (production plan, "What the import-skip experiment
showed").

## S2: `removed` block for a resource the root omits

Verdict: (a) no, (b) yes

Root: `module "m" { source = "./m" }`. `m/res.tf` holds
`resource "local_file" "this"` (`hashicorp/local` 2.9.1), so the real object
is a file on disk. The root adds `removed.tf`:

```hcl
removed {
  from = module.m.local_file.this
  lifecycle {
    destroy = false
  }
}
```

(a) The resource block stays, with `count = 0`. `plan` exits 1:

```
Error: Removed resource block still exists

  on removed.tf line 1:
   1: removed {

This statement declares a removal of the resource module.m.local_file.this,
but this resource block still exists in the configuration. Please remove the
resource block.
```

(b) `m/res.tf` is deleted. `plan -detailed-exitcode -out=p.tfplan` exits 2:

```
  # module.m.local_file.this will be removed from the OpenTofu state but will not be destroyed
  . resource "local_file" "this" {
...
Plan: 0 to add, 0 to change, 0 to destroy, 1 to forget.

Warning: Resource will be removed from the state

After this plan is applied, the resource module.m.local_file.this will not be
managed anymore by OpenTofu.
```

`apply p.tfplan` prints
`Apply complete! Resources: 0 added, 0 changed, 0 destroyed, 1 forgotten.`
`state list` is empty afterwards, and the file on disk still exists.

Wording differs from Terraform. Anything that matches Terraform's text must
change:
- The resource line reads `will be removed from the OpenTofu state but will
  not be destroyed`, not Terraform's `will no longer be managed by Terraform,
  but will not be destroyed`.
- The summary gains `, N to forget` (`Plan: 0 to add, 0 to change, 0 to
  destroy, 1 to forget.`).
- Apply reports `N forgotten`.

Consequence (Task 12): labels use variant (b). The labels resource is
absent from the root copy and `removed.tf` is added in the form above.
Gates or tests that count Terraform's "will no longer be managed" phrase
(production plan's release-test gate) need the OpenTofu wording.

## S3: `check` blocks, and other suite differences

Verdict: yes

With import blocks stripped (S1 diagnostic), both root suites pass in full
under `tofu`, including:
- the `check` block runs `visibility_change_warns` and
  `visibility_unchanged_passes`;
- `expect_failures = [check.visibility_unchanged]`;
- the `terraform_data.schema` / `var.repo` expect_failures runs.

`check` blocks behave as under Terraform 1.17.2.

The suites need two edits besides S1. Both are in
`terraform/modules/organization/tests/org.tftest.hcl`:

1. **`run.<name>.<output>` is not allowed in an `assert` condition.** Run
   `role_change_is_in_place` fails:

   ```
   Error: Unknown variable

     on tests/org.tftest.hcl line 82, in run "role_change_is_in_place":
     82:     condition     = github_membership.this["user2"].id == run.seed_member.membership_ids["user2"]

   There is no variable named "run".
   ```

   A minimal probe (`terraform_data` + output) shows the same error for
   `condition = run.seed.rid != ""`. The same reference is accepted in a
   run's `variables` block. Passing it through a run variable (two runs,
   `role_change_is_in_place` and `removed_member_leaves_plan`, lines 82 and
   107) makes the suite pass, with the assertion unchanged in meaning:

   ```hcl
   variables {
     ...
     seed_ids = run.seed_member.membership_ids
   }
   assert {
     condition = github_membership.this["user2"].id == var.seed_ids["user2"]
     ...
   }
   ```

   Result: `Success! 22 passed, 0 failed.` (exit 0).
2. **Teardown hits `prevent_destroy`.** After the suite, `tofu test`
   destroys what `seed_member` applied. `github_organization_settings.this`
   has `prevent_destroy = true`, so it prints:

   ```
   Error: Resource instance cannot be destroyed
   ...
   Resource instance github_organization_settings.this has prevent_destroy set,
   but the plan calls for it to be destroyed.
   ...
   OpenTofu left the following resources in state after executing
   tests/org.tftest.hcl/seed_member, these left-over resources can be viewed by
   reading the statefile written to disk(errored_test.tfstate) and they need to
   be cleaned up manually:
   ```

   It writes `terraform/modules/organization/errored_test.tfstate` (mock
   values; git-ignored by `*.tfstate*`), and **still exits 0**. Terraform
   1.17.2 on the same suite prints no error and writes no file
   (`Success! 22 passed, 0 failed.`).

   Handling: the file lies inside `//go:embed all:terraform` (`embed.go`),
   so a later `go test ./...` fails `TestEmbedHasNoTerraformDirs` and a
   local `go build` would embed the mock state. The suite is kept as it is:
   the runs after `seed_member` plan against its state, and `tofu test`
   keeps one state per configuration, so a seed run on a config without
   `github_organization_settings` would leave them nothing to plan against;
   `prevent_destroy` on the real resource stays. Instead, every `tofu test`
   loop deletes the file after a suite exits 0: engine CI's `tofu test`
   step and the full check, which becomes

   ```bash
   for d in terraform/modules/*/ terraform/root/*/; do export TF_DATA_DIR=$(mktemp -d); tofu -chdir="$d" init -backend=false -input=false >/dev/null && tofu -chdir="$d" test && rm -f "$d"/errored_test.tfstate || exit 1; done
   ```

   A failing suite keeps the file, to read what it left behind.
   `TestEmbedHasNoTerraformDirs` is unchanged. The engine has no Taskfile.

Full-check note: the plan's loop uses a separate `TF_DATA_DIR=$(mktemp -d)`
for `init` and for `test`. That fails under both binaries: `test` finds no
installed provider or modules.
- `tofu`: `there is no package for registry.opentofu.org/integrations/github 6.13.0 cached in …/providers`.
- Terraform 1.17.2: `This module is not yet installed`.

Engine CI already reuses one `TF_DATA_DIR` per dir, and the loop must do the
same.

## S4: `state pull` / `state push` under `enforced = true`

Verdict: yes

Root as in S1b (one `random_id`, state written encrypted with `k1`). Format
of the stored file (`jq -c keys`):

```
["encrypted_data","encryption_version","lineage","meta","serial"]
```

The encrypted **state** file starts with `{"serial":…,"lineage":…`, not
`{"meta"`. `serial` and `lineage` are in clear, and `.meta` holds one key
named after the key provider (`key_provider.pbkdf2.k1`). The encrypted
**plan** file is the one that starts with `{"meta"`. Its keys are
`encrypted_data,encryption_version,meta`, it is not a zip, and it is not
readable without the key. Without `TF_ENCRYPTION`, `state list` fails:
`Unsupported state file format: This state file is encrypted and can not be
read without an encryption configuration`.

| Step | Result | Stored file after |
|---|---|---|
| `tofu state pull > p.json` | exit 0. `p.json` is plaintext state (`check_results,lineage,outputs,resources,serial,terraform_version,version`, 1 resource, no `encrypted_data`) | unchanged |
| `tofu state push p.json`, same serial, same content | exit 0, **accepted** | encrypted, serial 1, new ciphertext |
| same serial, **different** content (resources emptied), via stdin | exit 1: `cannot overwrite existing state with serial 1 with a different state that has the same serial` | unchanged |
| same, with `-force` | exit 0 | encrypted, serial 3, empty |
| `tofu state push p1.json`, serial+1, same lineage | exit 0 | encrypted, serial 2 |
| lower serial | exit 1: `cannot import state with serial 1 over newer state with serial 2` | unchanged |
| different lineage | exit 1: `cannot import state with lineage "0000…" over unrelated state with lineage "…"` | unchanged |
| `tofu state pull \| jq '.serial += 1' \| tofu state push -` (stdin) | exit 0 | encrypted, serial 3 |
| `tofu state pull \| tofu state push -force -` | exit 0 | encrypted, same serial |
| `tofu state push` of an **encrypted** file (a copy of the stored envelope, serial+1) | exit 1: `Failed to read source state … This state file is encrypted and can not be read without an encryption configuration` | unchanged |
| pull from root A, `state push -` into root B with no state file yet | exit 0 | B encrypted, same lineage, serial 2 (source 1), `state list` shows the resource |

In short:
- Plaintext input is accepted, and the stored file stays encrypted.
- The same serial is refused only when the content differs; identical
  content is accepted and re-encrypted.
- The input of `state push` must be plaintext, whether a file or stdin.
- On the local backend a non-forced push stores exactly the pushed serial
  over an existing state. A push into an empty destination bumps it by one,
  and a `-force` push of different content stored serial 3 from 1. A
  `-force` push of identical content kept the serial.
- No `.backup` file was written by `state push`.

Consequence (Task 6): S4 = yes, so `copyTo`/`emptyState` stay, with every
temp file in a `0700` dir. `state push -` from stdin also works, which lets
the engine skip the plaintext temp file altogether.

## S5: rewrite state with a new key, no resource change

Verdict: yes

Each mechanism started from a fresh state written with `k1` alone. Then
`TF_ENCRYPTION` was set to `k2` primary with `k1` as fallback:

```json
{"key_provider":{"pbkdf2":{"k2":{"passphrase":"<k2>"},"k1":{"passphrase":"<k1>"}}},
 "method":{"aes_gcm":{"k2":{"keys":"key_provider.pbkdf2.k2"},"k1":{"keys":"key_provider.pbkdf2.k1"}}},
 "state":{"method":"method.aes_gcm.k2","enforced":true,"fallback":{"method":"method.aes_gcm.k1"}},
 "plan": {"method":"method.aes_gcm.k2","enforced":true,"fallback":{"method":"method.aes_gcm.k1"}}}
```

The mechanism ran next. Then `TF_ENCRYPTION` was set to `k2` alone and
`tofu state list` and `tofu plan -detailed-exitcode` were run.

| Mechanism | Exit | File rewritten (sha256 prefix before → after) | `.meta` after | `state list` with `k2` alone | `plan` with `k2` alone |
|---|---|---|---|---|---|
| (a) `tofu apply -refresh-only -auto-approve`, no drift | 0 | yes, `3a3d543e32e3` → `50a871a93614`, serial 1 | `key_provider.pbkdf2.k2` | `random_id.this` (exit 0) | `No changes.` (exit 0) |
| (b) `tofu state pull \| tofu state push -force -` | 0 | yes, `c427a3e1566b` → `badc7e0f7f4b`, serial 1 | `key_provider.pbkdf2.k2` | `random_id.this` (exit 0) | `No changes.` (exit 0) |
| (c) `tofu state pull \| jq '.serial += 1' \| tofu state push -` | 0 | yes, `8bc2237c0f4e` → `851f29d732da`, serial 2 | `key_provider.pbkdf2.k2` | `random_id.this` (exit 0) | `No changes.` (exit 0) |
| (d) extra: `tofu state pull \| tofu state push -`, same serial, no `-force` | 0 | yes, `6498c1243d5b` → `0b5825a69f32`, serial 1 | `key_provider.pbkdf2.k2` | `random_id.this` (exit 0) | `No changes.` (exit 0) |

No mechanism left the file on `k1`.
- (a) refreshes every resource, so on the GitHub roots it needs provider
  credentials and reads GitHub.
- (b), (c) and (d) are state commands and do not refresh.

Consequence (Task 7): rekey can ship. Use (c), pull → serial+1 → `push -`,
piped through memory so no plaintext file is written. It needs no
credentials and no `-force`, and the serial check still guards against a
concurrent write. It works on `forgotten/*.tfstate` as well, since it needs
no resources in config.

## TF_ENCRYPTION in JSON (for Task 5)

`TF_ENCRYPTION` accepts the JSON syntax. References to key providers and
methods must be bare traversal strings (`"keys": "key_provider.pbkdf2.k1"`,
`"method": "method.aes_gcm.k1"`). The template form `"${key_provider.pbkdf2.k1}"`
is rejected on every command:

```
Error: Invalid expression

  on TF_ENCRYPTION line 1:
  (source code not available)

A single static variable reference is required: only attribute access and
indexing with constant keys. No calculations, function calls, template
expressions, etc are allowed here.
```

The name in each file's `.meta` is `key_provider.<type>.<name>`. A
provider named after the key-id therefore puts the key-id in every file
(design C4).

## Error-marker wording (for Task 2)

The runner's retry markers that quote CLI text exist verbatim in OpenTofu
v1.13.9 source:
- `Error acquiring the state lock`, in `internal/command/clistate/state.go`;
- `Failed to query available provider packages` and
  `Failed to install provider`, in `internal/command/init.go`.

`No changes.` and the `Plan: ` prefix of the summary line are unchanged
(S1, S2), so `summaryLine` still matches. A summary can now end in
`, N to forget`.
