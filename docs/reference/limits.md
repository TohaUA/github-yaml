# Limits, retries and run flags

How a run behaves when GitHub, the network or the state store pushes back.

GitHub REST and GraphQL limits, 5xx and network errors, and state-store
errors are logged at once, waited out and retried within one bounded budget.
A write that may have half-happened is never retried.

## The CLI's own GitHub requests

Preflight and the other read-only checks go through one client per
invocation. Before every request it waits on a shared gate; a rate limit
blocks that gate for every request at once.

| Response | Kind | Action |
|---|---|---|
| 401 | — | no retry; the error adds `(token rejected; it may be expired or revoked)` |
| 403 or 429 with `Retry-After` | `retry-after` | shared block for `Retry-After` (0 becomes 1 s) |
| 403 or 429 with `X-RateLimit-Remaining: 0` | `primary` | shared block until `X-RateLimit-Reset` + 1 s |
| 403 or 429 whose body says `secondary rate limit`, or a bare 429 | `secondary` | shared block for 60 s, doubling per repeat of the request, capped at 15 min |
| GraphQL 200 or 403 with `errors` and `RATE_LIMITED` or `X-RateLimit-Remaining: 0` | `primary` | shared block until the reset + 1 s (60 s without a reset header) |
| GraphQL 200 or 403 with `errors` and `Retry-After` or a secondary-limit message | `secondary` | `Retry-After`, else 60 s doubling to 15 min |
| 500, 502, 503, 504, or a network error | `5xx <code>` / `network` | this request only: 2 s, 4 s, 8 s … capped at 2 min, ±20 % jitter, at most 10 attempts |
| anything else, including a 403 with no rate-limit signal | — | no retry |

A single wait longer than 65 min fails at once (`rate limited; would wait
<d>, limit 1h5m0s`), and so does a wait the budget cannot pay
(`gave up after <n> retries, waited <d>`). Log lines, on stderr, prefixed
`github-yaml: `:

- `rate limited (<kind>) on <METHOD> <path>: waiting <d> until <HH:MM:SS>Z (retry <k>, waited <total> so far)`
- `transient error (<kind>) on <METHOD> <path>: retrying in <d> (attempt <k>/10)`
- `resumed <METHOD> <path> after <d>`

No token, header value or body other than the status line is ever logged.

## OpenTofu children

Both roots pin the provider's `legacy_client = true` (the provider default,
and the client every proof ran on) and `max_retries = 3`. That client waits
out primary and secondary limits itself; with `TF_LOG_PROVIDER=WARN` each of
its waits is shown as `stack <name>: provider waiting on GitHub: <text>`.
While a `tofu` child runs longer than 2 min, `stack <name>: tofu
<op> still running after <d> (the provider may be waiting out a GitHub rate
limit)` is printed every 2 min, so a long wait never looks like a hang.
Every stack also prints `stack <name>: started` and `stack <name>: done
(<summary line>) in <d> [<phases>; <n> engine API calls]`. The phases show
where the time went; one that rounds to 0s is left out:

- `lookup`: the engine's own GitHub reads;
- `init`, `state`, `plan`, `show`: `tofu init`, `state pull`, `plan`, `show`;
- `replan`: the second plan of a stack whose ruleset bypass actors the token
  cannot read, with its `show` calls;
- `wait`: rate-limit waits and the back-off before a retry of the engine. A
  wait inside the provider counts as `plan`;
- `other`: the rest.

`engine API calls` are the requests the engine sent while planning that
stack, retries included. OpenTofu's own requests are not among them: the
engine cannot see them per stack.

When an `init`, `plan` or `apply` fails, its output is matched against known
errors (lines with a log-level tag such as `[WARN]` are ignored) and only the
failed command is rerun:

- a provider rate limit (`API rate limit exceeded`, `secondary rate limit`,
  `primary rate limit reached`): wait the stated reset (`[rate reset in …]` or
  `wait until …`) + 5 s, else 60 s doubling to 15 min, on a gate that holds
  every job before its next `tofu plan` or `apply`. It is bounded only by
  the budget and the 65 min single-wait cap. Line: `stack <name>: tofu
  <op> hit <marker>; waiting <d> then retrying (retry <k>)`.
- a transient error (REST or GraphQL 5xx, network errors, S3 `5xx` or
  `SlowDown` from the state store, provider install errors in `init`): 10 s
  doubling to 2 min, at most `--max-attempts` attempts. Line: `… (attempt
  <k>/<max>)`; after the last, `failed after <n> attempts on <marker>`.

The S3 backend also gets `-backend-config=max_retries=10`, and every plan and
apply carries `-lock-timeout=<--lock-timeout>`. In git mode a failed push of
the state branch is never retried beyond the rebase loop: it is `state not
pushed`.

## Flags

`plan`, `refresh`, `plan-all`, `apply` and `apply-all` take:

- `--retry-budget` (default `2h`): the wall-clock time one invocation may
  spend blocked on limits, shared by every stack and by the CLI's requests;
  `0` fails fast (no wait, no retry of any kind);
- `--max-attempts` (default `6`): attempts per tofu call on transient
  errors (rate-limit waits do not count);
- `--lock-timeout` (default `5m`): passed to every plan and apply; it only
  has an effect with `backend.lock: true` (S3 state);
- `--log full|summary` (default `full`; also on `unmanaged`): `summary`
  prints stack names, counts, class and gate results only, never OpenTofu
  output, plan text or attribute values (a visibility change warns as
  `visibility-change (<n> stack(s))`, without the repository). It is forced
  in a `public` config repo when `CI=true`;
- `plan` and `plan-all` also take `--classify` (see [Reasons](plan-output.md#reasons)).

`plan`, `apply`, `refresh`, `plan-all`, `apply-all`, `rename`, `forget`,
`untaint`, `state push`, `rekey` and `watch-workflows` take `--secrets op|env` (see
[1Password](config-repo.md#1password)).

`plan-all` ends `.plans/summary.txt` with `# retries: <n>, waited: <d>` and,
as its last line, `# digest: sha256:<hex>` (see [The digest](../ci.md#the-digest)); on stdout it
prints `retries: <n>, waited: <d>` and then `digest: sha256:<hex>`, the same
value. Two lines come before them, on stdout only:

- `phases: <phases>; <n> engine API calls (stacks: <s>, jobs: <j>)`: the sum
  over the stacks, so more than the run's own time with several jobs. It
  starts with `preflight`, the checks made for one stack after another
  before any is planned, whose requests no stack's own line counts;
- `API budget used: about <n> of <limit>`: how far GitHub's hourly REST
  counter for the token moved during the run, OpenTofu's requests included.
  It is approximate: anything else on the same token or App counts too, and
  GraphQL and the Dependabot App have budgets of their own. It is `unknown`
  when GitHub did not report the counter or the hourly limit reset during the
  run. For an organization planned with a personal token it covers the
  engine's requests only and says so.

## Exit 75

The CLI exits 0 on success; 1 on findings (`validate` problems, an unmanaged `dependabot` preview,
repositories `unmanaged` lists, `changed` refusing a diff, `export
--check`/`--check-unsupported` differences, a failed `--require` gate, `new`
on an existing repo, a hand-edited managed file that `upgrade` left alone, a
name `adopt-check` refuses, a staged change `update-check` does not accept,
a workflow `watch-workflows` finds not active,
`rekey` with `failed=` not 0, and every `plans pack` or `plans unpack` failure
once its flags and the config load: no or a wrong state key, a damaged
bundle, another plan digest or config directory, a `.plans` that is not
empty, a file it cannot read or write); 2 on a usage or runtime error (an unknown
flag included); 75 on a temporary failure. `-h` or `--help`, on its own or
after any command, prints the usage on stdout and exits 0. When `plan-all`
hits
several errors, the code is 1 if any `--require` gate failed (a gate failure
wins over 2 and 75); else 75 if every error is temporary; else 2. The two
temporary failures are told apart by their stderr line (prefixed
`github-yaml: `):

- `stopped mid-way`: a retryable error after the apply had begun writing
  (`Creating...`, `Modifying...`, `Destroying...` or `Importing...`). GitHub
  may be partly changed, so it is never retried and the stack's plan is
  deleted. Single stack: `task plan -- --repo X`, then (owner go)
  `task apply -- --repo X`. Batch: `task plan-all`, then (owner go)
  `task apply-all`.
- `state locked by another run`: `Error acquiring the state lock`, never
  retried; nothing was changed. In git mode another github-yaml run on this
  machine holds the lock: wait for it to end and rerun the same command;
  never remove the lock by hand. OpenTofu's lock on a local state file is
  held only while its process runs. With S3 state, if no other run is
  active, the owner runs `tofu force-unlock <ID>` for that stack; the CLI
  never runs it. The config repo runbook covers both modes under "After
  exit 75".

In git mode, `state not pushed` means GitHub was changed and the
state commit is kept in `.state/`: run `state push` before anything else.

go-task reports 201 for any failing command: read the stderr line, or run
`task -x …` to get the CLI's own exit code
([go-task exit codes](https://taskfile.dev/docs/reference/cli#exit-codes)).
