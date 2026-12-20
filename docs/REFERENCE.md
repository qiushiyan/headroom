# headroom reference

Commands, the model behind them, shell integration, configuration and the
developer loop. The [README](../README.md) is the user-facing story; this is
the rest. The mental model, the reverse-engineered vendor contracts and the
code's ownership map are in [DESIGN.md](../DESIGN.md); what a change must
keep, for contributors, in [AGENTS.md](../AGENTS.md).

## Commands

`headroom --help` lists every command, and `headroom <command> --help` is that
command's reference: what it does, its flags with their defaults and allowed
values, what it prints, and its exit codes. The pages are generated from the
grammar the binary parses, and print whatever the configuration says. What
holds across commands:

- **Which vendor.** Commands that act on one account — `launch`,
  `accounts add`, `accounts remove`, `accounts reserve` — act on Claude Code
  unless `--vendor codex` says otherwise, so an invocation without it means
  what it always meant. Commands that report — the board, `models`, `limits`,
  `refresh` — cover every vendor on the machine unless `--vendor` names one.
  `login` and `headless` are Claude Code only. Antigravity (`--vendor agy`)
  is reported and never acted on: `launch` does not take it, and `accounts
  add`, `remove` and `reserve` refuse it. A command naming a vendor this
  machine does not have fails saying so, except `accounts add`, which is how
  the first Codex home comes to exist.
- **Arguments for the vendor.** `launch` passes its arguments to `claude` (or
  `codex`) unchanged. headroom's flags come first and end at the
  first argument or at `--`: `headroom launch fix it` and `headroom launch --
  --resume <id>` both reach the vendor, and a vendor flag before any argument
  needs the `--`.
- **Errors and exit codes.** A failure prints `headroom: error: <what failed>`
  on stderr and exits 1. Arguments headroom cannot accept also print the
  command's usage line and exit 2, having run nothing. `check` exits 2 for
  INCONCLUSIVE, `headless place` exits 3 when every account it could take
  is refused, and `login start`, `finish` and `cancel` exit 3 when they
  refused with nothing spent or sent — each printing its JSON document for
  every outcome that names an account. A configuration headroom refuses — a
  relative `HEADROOM_HOME` — makes every command except help, `version` and
  `check` exit 1 until it is fixed; `check` reports it as a `config:` FAIL.
- **The board, three ways.** `headroom`, `headroom board` and `headroom
  accounts` show one list in vendor order — Claude Code, Codex, Antigravity.
  Each section refreshes independently. `--compact` draws one row per
  account. `--json` prints one document after a refresh round for each
  included vendor. `headroom limits` prints that document from disk alone,
  for a script or a status line.
- **Model previews.** `headroom models` shares one board round across the
  models. The state and figures describe the next choice in this directory.
  `room` counts eligible accounts with fresh, comfortable readings divided
  by all discovered accounts. The next choice can still be `unknown` because
  placement tries an idle account whose figures have aged out. Each pair
  gives percent used and time to reset. A dash means no reset was reported.
  Use `headroom launch --dry-run -- --model fable` to inspect a Claude choice
  or `headroom launch --vendor codex --dry-run` for Codex.
- **Retired verbs** — `sessions`, `resume`, `resolve`, `launches`,
  `accounts ledger` — and the flags `launch --auto` and `--last` are unknown
  words: headroom refuses them before reading any configuration, on stderr,
  with exit 2 and nothing on stdout, so a stale shell function that still
  calls one stops instead of misreading a reply. None of those names comes
  back with another meaning.

## How it works

There is no account list: Claude Code's default `~/.claude` plus every
directory under `~/.claude-accounts` (one per extra login, named by its
email) *is* the account set — and `~/.codex` plus `~/.codex-accounts` is
Codex's, with its own `.order`, `.reserved` and `state.json`. Each Claude Code
account, including the primary, uses the Keychain item for its config dir
when readable; otherwise headroom reads `.credentials.json` inside the real
config dir. An account whose Keychain item exists but did not hand its login
to this session — an ssh session's sealed Keychain, or a locked one — shows
*login kept in the Keychain* with its health unknown: its sessions
elsewhere use that login, and one made here would be ignored. Headroom calls the same usage endpoint Claude Code's own `/usage`
screen calls and renders the result. That endpoint budgets roughly one
request per minute *per account*, so headroom records its requests and
responses. An early refresh replays headroom's newest answer instead of
showing an older one.
Bars and percentages keep their severity colours when observations become
stale; the stale caption and dim time fields communicate age separately.
The current response contract requires `limits[]`; historical usage envelopes
are reported as unreadable by `check`.

Codex logins are plain files: each home's `auth.json` names the account, the
plan and the access token, and headroom reads the usage endpoint Codex's own
client reads. Before headroom's first fetch a Codex account's usage is
unknown — nothing is inferred from Codex's session files. When the vendor says
an account is blocked (a reached limit, spend control), the board says so
whatever the percentages read, and does not count it as a choice. Only Codex's
file credential store is read; a keyring login shows as not logged in, and
`check` says why.

Antigravity has one account, the machine's agy sign-in. headroom reads its
quota by running `agy -p /usage` from its own accounts root, with every
credential variable stripped, and reads nothing of the sign-in; the row is
named by the email that read's log names. A read agy declines shows its exit
status (`vendor_failed`) and sends you to `agy`, never to a login.

A machine can ask about an account only while a session there keeps its
token live, so on a machine that does not use an account its figures age.
With the same accounts on several machines, `HEADROOM_PEERS` on each names
the others as ssh reaches them: the board, `models`, `--json` and `refresh` then also
pull each one's own newest Claude Code and Codex readings over ssh (it runs
the hidden `headroom readings` there, read from disk alone), and every
surface — placement included — uses the newest reading of each account,
whichever machine made it. The board captions such figures `via <machine>`
and the JSON documents name it in `usage.peer`; `limits` reads the last pull
and pulls nothing. On a machine that pulls, figures count as current for
placement's fifteen minutes whoever read them. `check` says how each named
machine last answered, and fails a name that is no ssh destination, which no
other command refuses over. Each machine needs the same headroom build. Why
it is shaped so: DESIGN.md § Readings from other machines.

`check` exits 0 for PASS, 1 for failed assertions, or 2 for INCONCLUSIVE.
Failures identify vendor drift or headroom's own state problems, and name the
vendor. Rate limiting, transport failure, lock contention, a valid newer state
schema, a login the Keychain did not give this session and any Codex 401 are inconclusive. An unclaimed request is marked untested; a received response
can still be checked when recording it fails. The board likewise keeps its
endpoint result and figures visible alongside a persistence warning.

Session transcripts on this setup are machine-global (every account's
`projects/` links to one store), so any account can continue any
conversation: `launch -- --resume <id>` routes it back to the account that
last drove it, and `launch --account … -- --resume <id>` moves it to another.

headroom is **read-only** toward that system: it never refreshes a token and
no observation path writes anything of Claude Code's — Claude Code owns login
and session state. It keeps files of its own — `state.json`, the launch log
`launches.jsonl`, `headless.json`, and `.login/` for each account's login
lock and handed-off sign-in — and `.reserved` when `accounts reserve` writes
it; the only vendor-state mutation is an explicit user command naming its
object — `accounts remove` deleting the removed account's own Keychain item
— refused while liveness is active or unverifiable. Launch routing belongs to headroom too: it validates the
account and builds the child environment, neutralizing an inherited
`CLAUDE_CONFIG_DIR` (for Codex, `CODEX_HOME` and the ambient credential
variables). No Codex or agy file is ever written. Shell wrappers provide personal
preflight and flags;
[DESIGN.md](../DESIGN.md) explains that ownership boundary and its vendor contracts.

### Automatic placement

A bare launch chooses its account, and says what it chose; naming one with
`--account` is the only other way to decide it, and lasts for that launch:

```
headroom launch: alice@example.com · auto · 5h 1% · week 3%, resets in 4.2d · load 0 (next: bob@example.com)
```

- **Load** counts one step per ten points of five-hour usage, one per busy
  session and one per launch in the last fifteen minutes. A launch already
  counted as busy counts once.
- **A new Claude Code session favours expiring quota.** When a reading at
  most fifteen minutes old shows the shared week and all reported model
  weeks resetting within 24 hours, the account ranks one step lighter.
  `weekly reset soon (−1 load)` explains the adjustment in the launch line
  and `--dry-run`. The load shown on every surface stays unchanged.
- **The usual cutoff is 80% on any limit.** An expiring week gets an 85%
  cutoff. At 80–84% weekly usage the account must have no busy sessions or
  recent launches to stay in the running. Five-hour limits, known session
  owners, headless placements and Codex keep the 80% cutoff. If every
  eligible account is near a limit, an ordinary launch takes the one
  whose highest usage is lowest. A headless placement waits.
- **Lowest adjusted load wins.** Ties go to the most room below the weekly
  cutoff per hour left, judged by the tightest weekly row, then to the
  account used least recently. `headroom models` still reports `low` at 80%
  on an applicable limit, even if this launch will use that account.
- **A model's own weekly limit admits the launches that ask for it**, and
  ranks nothing: with `-- --model fable` (or `claude-fable-…`), an account
  whose Fable figure is 90% or more, or unreadable, cannot take the launch,
  one named with `--account` included, and an account with no Fable figure is
  tried. With none left, nothing starts, and the error's last line says when
  Fable renews and the ways on.

Usage figures come from disk: the launch itself asks no network, so it adds a
few tens of milliseconds. Figures older than fifteen minutes are *lower
bounds* — a window whose reset has passed counts as empty, and a Claude Code
weekly window as renewing seven days after the reset that passed — and an account
that cannot be asked (its token aged out because nothing has used it) is tried
rather than avoided, with the line saying how old its figures are. Its own
launch then counts against it, so a second one does not follow blindly. An
account is left out only on positive evidence: not logged in, login expired,
blocked by the vendor, or a broken sessions link; an automatic launch's line
counts the accounts an expired login left out and names `headroom login`. Or because you said so: an
account bought for one job can be kept to it, worktrees included.

```sh
headroom accounts reserve alice@example.com ~/dev/work ~/dev/work-cms
```

Automatic launches and headless placements elsewhere then never choose it, and
in those repositories it is ranked like any other: a reservation never makes
an account go first. Naming it still works anywhere; a resumed session
outside the repositories moves off it. `accounts reserve`
bare lists what is kept and `--clear` drops one. A directory that goes missing
leaves the account launchable only by name, and a `.reserved` that cannot be
read refuses automatic choices until it is fixed.

Choosing and recording happen in one locked step in `state.json`, so launches
started together — an agent fanning out several sessions — see each other.
Every launch is recorded, named ones included: they are load too.

A launch that names a session by id (`--resume <id>`, `--session-id <id>`)
follows the account that last drove it while that account is not near a limit,
so the session keeps its prompt cache. Otherwise the ordinary cutoffs apply
and headroom records any move.
`--continue` and a bare `--resume` are placed like new sessions.

Placement happens once, at launch. A long session can exhaust its account.
Headroom never moves a running session.

Each launch and headless placement appends one line to `launches.jsonl`
beside `state.json`: when, the vendor, how it was decided, the account, the
working directory, the session it named and, for a Fable launch, the
account's Fable figure. The log includes any reset preference in load steps.
`tied` counts accounts at the same adjusted load, including the chosen
one when it has room.

```sh
jq -c 'select(.mode == "auto") | {at, chosen, reason, reset_credit, tied}' ~/.claude-accounts/launches.jsonl | tail
```

Deleting it changes no launch.

### Renewing a login from elsewhere

`headroom login` renews at this machine's terminal. An approver elsewhere —
an agent with shell access, or you on another machine — renews one account
in commands that each return, and nothing opens here:

```sh
headroom login --dry-run --json                  # the plan: each login's end, what is due, what is held
headroom login start alice@example.com           # JSON with the URL; a holder waits ten minutes for the code
printf '%s\n' 'code#state' | headroom login finish alice@example.com   # sends it once; renewed, or why not
headroom login status alice@example.com          # the sign-in as it stands, and how it ended
```

Exit 3 means this call spent or sent nothing — the document's `reason` says
what to fix, and the same command runs again, except on `exchanging`, when a
code already went: ask `status`. Exit 1 means the sign-in is over, except on
`no_reply`, when the answer was lost and the code may have gone: ask
`status`, never `start`. One
sign-in per account: a second `start` returns the same URL, and the batch
and a sign-in never renew one account at once. An account whose login lives
in a Keychain the session cannot read — an ssh session's, or a locked one —
is refused at `start`, before any approval. A sign-in that ends without a
renewal names the holder's log, and the plan names it on the account's line
(`· last sign-in Oct 27 (2h ago): wrong_account`) until the next `start`; one
whose holder went away has no end anyone saw, so it reads `last sign-in
started …` and its `finished_at` is `null`.
`headroom login start --help` and `finish --help` list every reason;
[docs/specs/login-handoff.md](specs/login-handoff.md) is the contract.

### Programs that run their own sessions

A pipeline or eval runner that starts `claude` under a config dir of its own
spends the subscriptions through headless tokens rather than logins, minted
once a year per account at your terminal:

```sh
headroom headless mint alice@example.com     # opens the approval page; the token is stored 0600, never printed
headroom headless                            # every account: whether it holds a token, and when it ends
```

Per session the program asks `headroom headless place` (JSON: the account and
a placement id; exit 3 when every token account is near a limit, with when
room returns), takes `headroom headless token <account>` into
`CLAUDE_CODE_OAUTH_TOKEN`, and reports the session's process with
`headroom headless started <placement> <pid>` — a launcher that execs the
vendor reports its own pid. The session then counts as busy on that account,
for your launches too, until it exits. A program running under another
`HOME` reaches your headroom by setting `HEADROOM_HOME` to your home.
[docs/specs/headless.md](specs/headless.md) is the contract.

## Shell integration

Short names are the shell's business; routing stays headroom's. The
patterns below are what the author runs, reduced to the engine calls:

```sh
# the two daily verbs
x()   { headroom launch -- "$@"; }                   # let headroom pick the account
xa()  { headroom launch --account "$1" -- "${@:2}"; } # one session on <account>
xacc(){ headroom accounts --compact; }               # the board, one row per account; it records nothing

export HEADROOM_LAUNCHER_FORMAT="xa %s"              # the board advertises this spelling

# Codex: the same two verbs. Plain `codex` stays the vendor's own default.
cx()  { headroom launch --vendor codex -- "$@"; }
cxa() { headroom launch --vendor codex --account "$1" -- "${@:2}"; }   # cxa <account> resume → continue there
export HEADROOM_CODEX_LAUNCHER_FORMAT="cxa %s"
```

The out-of-quota flow in the README becomes `xa <other> --resume <id>` from
the session's project, or `x -c` for the newest session there. A flag for
headroom itself — `--dry-run` — needs a function of its own, because
everything typed after `x` goes to the vendor.
Flags every session should carry — `--dangerously-skip-permissions`, say —
go after the `--` inside the wrapper. Per-account names (`x-alice`) are a
loop over `~/.claude-accounts/*` at shell init; the author's version also
generates short local-part aliases when unambiguous.

A wrapper passes names and flags and nothing else. `CLAUDE_CONFIG_DIR`,
`CODEX_HOME` and every validation stay in `headroom launch`, which
is re-resolved from PATH at every keystroke while a shell function is frozen
at shell init. When `headroom` is missing or refuses, a wrapper stops rather
than falling back to bare `claude` or `codex`.

A tool that spawns `claude` or `codex` headlessly joins the same door by
running `headroom launch [--vendor codex] --` in front of its arguments:
launch execs the binary, so stdio, signals and the exit status are the
child's. Its sessions are placed like any other, and one that passes
`--session-id <uuid>` on its first turn and `--resume <uuid>` after keeps one
account across turns. The launch line goes to stderr. A tool with a config
dir of its own uses headless tokens instead (above).

## Configuration

Nothing needs configuring on a standard install; environment variables re-point the defaults:

| Variable | Default | Meaning |
| --- | --- | --- |
| `HEADROOM_HOME` | `~` | Re-points everything home-derived, for every vendor: the primary dirs (agy's `.gemini/antigravity-cli` among them), the session stores, the accounts roots `.claude-accounts`, `.codex-accounts` and `.agy-accounts`. A test's sandbox, or a program under another `HOME` reaching this one; a launch of the primary refuses under it |
| `HEADROOM_LAUNCHER_FORMAT` | `headroom launch --account %s` | How the board spells the command that launches an account (`%s` = its name) — display only; a shell integration sets it to its own names (`x-%s`) |
| `HEADROOM_CODEX_LAUNCHER_FORMAT` | `headroom launch --vendor codex --account %s` | The Codex counterpart of `HEADROOM_LAUNCHER_FORMAT`. Log-in hints keep the engine's own spelling whatever this says |
| `HEADROOM_CODEX_PRIMARY_NAME` | *(derived)* | The name the primary `~/.codex` answers to, derived and pinned like `HEADROOM_PRIMARY_NAME` |
| `HEADROOM_PEERS` | *(none)* | The other machines with the same accounts, as ssh reaches them without a prompt (an alias or `user@host`, comma- or space-separated), whose Claude Code and Codex readings this machine pulls (How it works). Unset, nothing is pulled and nothing changes |
| `HEADROOM_PRIMARY_NAME` | *(derived)* | The name the primary `~/.claude` answers to — in `--account` and the board's launcher column. Unset, it is the local part of the primary's logged-in email (`alice` for `alice@example.com`; `primary` before any login); set it to keep one name whoever is logged in. It is a name only: records name the dir, so changing it, or shells holding different values, changes nothing they say |

Two settings are files beside the accounts: `~/.claude-accounts/.order`, the
board's order after the primary, which you edit, and
`~/.claude-accounts/.reserved`, which `headroom accounts reserve` writes.
`HEADROOM_USAGE_URL` and `HEADROOM_CODEX_USAGE_URL` re-point the usage
endpoints for tests.

## Developing

```bash
make check       # vet, go fix -diff, the race-enabled suite, gofmt
make test-pty    # the board, through a real pty (expect(1))
make golden      # rewrite the help pages after an intended change; review the diff
make install     # build into ~/.local/bin, renamed into place
```

[AGENTS.md](../AGENTS.md) is what a change must keep;
[DESIGN.md](../DESIGN.md) the mental model, the reverse-engineered vendor
contracts and which package owns what — read it before touching parsers,
`check`, the session store, or anything Keychain-related.
