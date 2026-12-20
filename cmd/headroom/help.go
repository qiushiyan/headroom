package main

import "github.com/qiushiyan/clikit"

// The prose that is not one command's own: the root page, and the sections
// several pages return from one value.

const rootHelp = `Bare, headroom is the board (see headroom board --help): it shows every account and
records nothing. A bare headroom launch balances load across accounts. Use headroom
launch --account <name> for one session on the account named.

An account is a config dir: Claude Code's primary is ~/.claude and the others are
~/.claude-accounts/<email>; Codex's are ~/.codex and ~/.codex-accounts/<email>. Commands
that report — the board, models, limits, refresh — cover every vendor on this machine
unless --vendor names one. Commands that act on one account — launch, accounts add and
remove — act on Claude Code unless --vendor says codex. login and headless are
Claude Code only.

Antigravity (--vendor agy) is observed, never launched: its one account is the machine's
agy sign-in, read by running agy -p /usage. The board, models, limits, refresh and check cover it;
launch, login, headless and account changes do not.`

var configuration = clikit.Section{
	Title: "Configuration",
	Body: `Nothing needs configuring on a standard install. These variables re-point the defaults:

  HEADROOM_HOME                    the home both vendors' dirs and accounts roots derive from:
                                   a test's sandbox, or this home reached from a process whose
                                   HOME is another; a launch of the primary refuses under it
  HEADROOM_PRIMARY_NAME            the name ~/.claude answers to (default: its email's local part);
                                   a name only: what headroom records follows the dir, whatever it is called
  HEADROOM_LAUNCHER_FORMAT         how the board spells an account's launch command (%s = name)
  HEADROOM_CODEX_PRIMARY_NAME      the name ~/.codex answers to
  HEADROOM_CODEX_LAUNCHER_FORMAT   the board's Codex launch command
  HEADROOM_PEERS                   other machines with the same accounts, as ssh reaches them
                                   (comma- or space-separated): each one's newest Claude Code and
                                   Codex readings are pulled over ssh and the newest reading wins

A relative HEADROOM_HOME makes every command refuse until it is fixed; headroom check
says which.`,
}

const boardHelp = `The board shows the vendors on this machine in order — Claude Code, Codex, Antigravity.
Each account's block shows its limits, percent used, reset times, health and launch load.
← next marks the account a bare launch would take for that vendor. The board records
no routing and starts no sessions.

On a terminal, each section refreshes independently until five minutes pass without a
key. Press r to request a refresh for every section, ↑/↓ or k/j to scroll, q or esc to quit.

--compact draws one row per account: each limit's percent and time to reset (not started
for a Codex window nobody has spent against), then every warning the block would show. →
marks the next account, a red ! a dir logged in as another account, and a red name an
account that cannot be used.

Off a terminal — a pipe, a script, a hook — it prints the board once and exits 0. --json
prints it as a document after one refresh round, for a script that wants fresh figures;
headroom limits prints the same document from disk alone, without probing or asking.`

var boardDocument = clikit.Section{
	Title: "The JSON document (schema 8)",
	Body: `{"schema": 8, "generated_at": RFC3339,
 "accounts": [{
   "vendor": "claude"|"codex"|"agy", "name", "email", "launcher", "plan",
   "health": "ok"|"no_login"|"relogin_required"|"bad_blob"|"unknown"|"unprobed",
   "usage": null | {"observed_at": RFC3339,
     "source": "live"|"headroom_cache"|"claude_cache"|"peer", "peer": machine (source peer),
     "fresh": bool, "allowance": "unknown"|"allowed"|"blocked"|"bad",
     "limits": [{"kind", "group", "model", "label", "percent", "percent_state",
                 "resets_at": RFC3339|null, "reset_state", "identity_state", ...}]},
   "attempt": {"state", "http_status", "next_eligible_at"},   the newest request, not the account
   "load": null | {"value", "busy", "launched"}}],
 "problems": [{"vendor", "section", "detail"}]}

Select limits by kind, group and model, never by label. A *_state of "bad" means the
field did not parse: its value is not a reading. usage.observed_at says how old the
figures are, and a "peer" source the machine of HEADROOM_PEERS whose reading is newest;
load is null from limits, which reads no process table.`,
}

const launchHelp = `Execs claude — or codex under --vendor codex — on the account decided, with the child's
environment built from that decision alone: an inherited CLAUDE_CONFIG_DIR (for Codex,
CODEX_HOME and its credential variables) is stripped, never obeyed. The process is
replaced, so the vendor's exit status is the command's.

How the account is decided:
  bare          balance load across accounts
  --account N   that account, for this one launch

For a new Claude Code session, "weekly reset soon (−1 load)" gives an account one
step of preference when fresh figures show its shared week and any model weeks
reset within 24 hours. The load shown stays unchanged. At 80–84% weekly usage,
only an account with no busy sessions or recent launches gets this preference.
The five-hour cutoff stays at 80%.

Every launch says on stderr where it went and why before the vendor starts, as one line:
  headroom launch: a@x.com · auto · 5h 12% · week 33%, resets in 2.1d · load 2 (next: b@x.com)
A figure that is not a fresh measurement says so: ≥12% is a lower bound from figures older
than fifteen minutes, "window ended" a window whose reset has passed, ?% a percent that
did not parse. A bare launch with -- --resume <id> or -- --session-id <id> follows the
account that last drove that session while it has room, and records where it went.

A launch with -- --model <m>, where <m> has a weekly limit of its own (Fable: fable,
claude-fable-5-2), never runs on an account at 90% or more of that limit or whose figure
for it is unreadable, a named account included. An account with no figure for it is
tried. The line adds the figure ("Fable (7d) 41%"). When no account qualifies, nothing
starts, and the error's last line says which account's limit renews first, when, and
what can be done until then.

Codex's sessions are shared across its accounts: headroom launch --vendor codex --account
<other> -- resume continues one on another account.`

var launchExamples = clikit.Section{
	Title: "Examples",
	Body: `  headroom launch                                   balance load automatically
  headroom launch --account a@x.com -- --resume 1f2e…   continue a session on a@x.com
  headroom launch --dry-run                         what a bare launch would choose, and why
  headroom launch -- --model fable                  an account with Fable room, or a refusal
  headroom launch --vendor codex --account a@x.com -- login`,
}

const limitsHelp = `What is already known about every account's limits, as the board's JSON document (see
headroom board --help), read from disk alone: no health probe, no credential read, no
request — about 10ms against the board's 300ms, so a statusline can ask often. health reads
"unprobed" and load is null. Fresher figures come from the board, headroom --json and
headroom refresh, all under the same per-account request budget.`

const loginHelp = `Renews Claude Code logins: one claude auth login per account, in turn, its approval page
opened in the Chrome profile matched to the account's email, or the default browser when
none matches. Bare, it renews each login that ends within --within days, has ended, or was
never made; names renew exactly those, and --all every account, so their logins end
together.

It prints the plan first — every account's login end and where each chosen one's page
opens (all --dry-run prints) — then reads each credential back after its login: ✓ with the
new end, or ✗ when nothing changed or the dir is now logged in as another email. It ends on
the earliest end among the logins renewed, and on a headroom login command naming the ones
that did not take, if any; then it exits 1.

Over ssh from another machine nothing opens here: open the printed URL where you are, in a
browser signed in as the account, and paste the code it shows. An ssh session cannot read
the login Keychain until security unlock-keychain runs in it; accounts whose login lives
there are left alone and named.`

const handoffHelp = `For an approver elsewhere — an agent with shell access, which cannot keep a terminal open —
start and finish renew one account's login in two commands that each return: start prints
the sign-in URL as JSON and leaves a holder waiting for the code; finish sends it the
code#state the page showed, read from stdin, and prints whether the login took. status and
cancel inspect and end the sign-in. Nothing opens on this machine. The contract is
docs/specs/login-handoff.md.`

const loginStartHelp = `Starts the account's sign-in for an approver elsewhere and prints it as JSON on stdout:
  {"schema": 1, "account", "email", "state", "reason", "problem", "url", "started_at",
   "expires_at", "finished_at", "login_ends_at", "reused"}
Nothing opens on this machine: open url in a browser signed in to claude.ai as email, click
Authorize, and send the code#state the page shows to headroom login finish. A holder waits
for it until expires_at, ten minutes; a second start returns the same sign-in, reused true.

It exits 0 with state awaiting_code. It exits 3 when nothing was started and no approval is
owed — reason says why and problem what to do: keychain_unreadable, keychain_unknown or
identity_unreadable (this session cannot renew the account), busy (another headroom login is
renewing it; start again in a moment), exchanging (a code is being exchanged; ask headroom
login status), protocol (a sign-in held by another headroom build waits). It exits 1 when
the sign-in could not be started (no_url, screen_changed, holder_failed).`

const loginFinishHelp = `Reads one line from stdin, the code#state the sign-in page showed, sends it to the
account's waiting sign-in, and prints the sign-in as start does, with the verdict. The code
is sent only when it carries the state of the URL start printed and the account's login can
still be read where it was; a code is never sent twice.

It exits 0 with state renewed, login_ends_at the new end. It exits 3 when this call sent
nothing: code_malformed or code_other_signin (send the code from the page of start's URL),
keychain_closed or keychain_unknown (the Keychain stopped answering this session), or
record_failed — the sign-in still waits, so fix what problem names and finish again;
protocol, when a holder of another headroom build waits; and exchanging, when a code
already went: ask headroom login status. It exits 1 when the sign-in
is over without a renewal: vendor_rejected, vendor_ended, wrong_account, not_renewed,
stored_elsewhere, expired, cancelled or holder_gone — start again; outcome_unknown — check
headroom login --dry-run before starting again; and no_reply, when the answer was lost and
the code may have been sent: ask headroom login status, never start.`

const headlessHelp = `For a caller that runs Claude Code sessions headless under a config dir of its own — an
eval runner — and wants them spread over the subscriptions the way automatic launches
spread. headroom decides and records; the caller starts the session itself, on the
account's headless token. The caller's contract is docs/specs/headless.md.

Bare, it lists every account's headless token: whether there is one, when it ends, and why
a placement would not choose the account. Tokens are never shown here.`

const placeHelp = `Decides which account the caller's next headless session spends, records the decision as
load the person's own launches steer around, and prints it as JSON on stdout:
  {"schema": 1, "placed": bool, "account", "placement", "reason", "token_ends_at",
   "refusal", "retry_at", "notes": [...], "accounts": [{"account", "eligible", "excluded",
   "near_limit", "room_at", "load", "busy", "pending", "observed_at", "stale",
   "session", "week"}]}
It exits 0 placed, and 3 refused — every account it could take is near a limit or
excluded — with the document saying why and, in retry_at, when room returns (null when
waiting alone will not help). Report the session's process with headroom headless started
<placement> <pid>, and fetch the token with headroom headless token <account>.`

const accountsHelp = `Bare, the account board (see headroom board --help). Its subcommands change the set of
accounts: add seeds a new account's dir, remove deletes one, reserve keeps one for certain
repositories.`

const addHelp = `Seeds the dir for a new subscription: ~/.claude-accounts/<email> (or ~/.codex-accounts/
<email> under --vendor codex), its session store linked to the machine-global one so every
account sees every session. --share-config links a whitelist of the primary's config —
settings, skills, commands — into it; --share-config=<dir> links every entry of that dir.
A login, its history and its session registry are never linked, whatever the source holds.
For Claude Code, the primary's settings.json is linked whenever the share does not provide
one, flag or no flag: every account prunes the one session store by its own settings, so an
account with settings of its own can delete every other account's history.

Then log in once: for Claude Code, headroom launch --account <email> and /login in the
session; for Codex, headroom launch --vendor codex --account <email> -- login. Antigravity
is refused: agy keeps one sign-in per macOS user.`

const removeHelp = `Removes an extra account: deletes its Keychain item and its dir, and scrubs .order and
any reservation.
Refused while a session is live on it, or when that cannot be verified. Bare, it names the
removable accounts and refuses; it asks y/N unless --yes. Transcripts are machine-global
and survive. Also removes stranded <name>.lock debris. Codex accounts are
never removed — headroom cannot tell whether a codex session is running on a home — and the
refusal names the dir to delete by hand. Antigravity's one account is agy's own sign-in,
never removed by headroom.`

const reserveHelp = `Keeps an account for certain repositories. Bare, it lists every reservation; with
directories it replaces the account's reservation; --clear drops it.

An automatic launch or headless placement outside those repositories never chooses the
account. Inside them it is ranked like any other account: a reservation says what an account
may be used for, never that it goes first, and every other account stays available there. A
launch that names its account is not affected, and a resumed session moves off the account
when its directory is outside them. Where a launch is decides this: the
directory it starts in, a session's own directory on a resume, a headless caller's working
directory.

A repository counts with every worktree of it, wherever they live. A directory in no
repository counts with everything under it. If a directory later goes missing the account
stays kept: it can then be launched only by name.

The reservation lives in .reserved in the accounts root. While that file cannot be read,
automatic choices refuse and launches that name their account still run.`

const checkHelp = `Verifies the reverse-engineered vendor facts headroom relies on — credential, identity and
usage-response shapes, the binary's seams, the session store's topology and retention —
and headroom's own state, for every vendor on this machine. Run it after a Claude Code or
Codex update, or when the board looks wrong. One line per assertion: ok, FAIL, or ?? for
one it could not test (rate limited, offline, a stale token). It exits 0 when everything
passed, 1 on any FAIL — a configuration headroom refuses among them — and 2 when nothing
failed but something could not be tested.`

const readingsHelp = `Prints this machine's own newest reading of every account of one vendor, as the usage
endpoint sent it, for another machine's headroom to pull over ssh. A machine names the ones
it pulls from in HEADROOM_PEERS; nobody runs this by hand. Read from disk alone, so it
answers where the login Keychain is sealed. An account appears only when it is known by
its identity and this machine holds a reading of its own of it; readings this machine
pulled from others are never among them, and a vendor this machine lacks answers [].

{"schema": 1, "vendor": "claude"|"codex",
 "readings": [{"account": "uuid:<id>", "name", "fetched_at_ms", "body": {...}}]}`

const refreshHelp = `Asks the usage endpoint about every account the budget lets it ask (for Antigravity, runs
agy -p /usage), stores the answers and prints nothing: the round headroom --json runs,
without the health probes or the document. An automatic launch leaves one running for the
next launch's figures. With HEADROOM_PEERS set it also pulls each machine named there
(Claude Code and Codex, at most once a request spacing): the board then captions a newer
reading of theirs "via" that machine, and the JSON documents name it in usage.peer. It ends within about twelve seconds; SIGTERM, SIGINT
or SIGHUP stop it within one, with the request it abandoned recorded.`
