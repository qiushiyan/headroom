---
name: headroom
description: Day-to-day use of the headroom CLI — quota per Claude Code, Codex or Antigravity account, launching on the least-loaded or a named account, continuing a rate-limited session on another account, checking the board after a vendor update.
disable-model-invocation: true
---

Several Claude Code logins coexist here, one per config dir: `~/.claude` is
the **primary**, `~/.claude-accounts/<email>` each **extra**. `headroom`
reads them all. Answer from its output, and hand every launcher to the user
as a command to run — a launcher execs `claude` in the user's terminal.

Names: an extra is its email; the primary is its login's local part
(`alice`), or `HEADROOM_PRIMARY_NAME`. The board's launcher column shows
the spelling this machine uses (`headroom launch --account <name>`, or a
shell's `x-<name>`) — quote that spelling.

## Read

- **Compare models** — run `headroom models` in the target repository.
  Read the next choice's state and percent used / time to reset. `room`
  counts eligible accounts with fresh readings below 80% over all discovered.
  Opus and Fable share accounts, so their counts overlap. A launch chooses
  again. Antigravity groups report usage only.
- **Quota** — `headroom` lists Claude Code, Codex and Antigravity in order.
  Off a terminal it prints one frame. For Claude Code and Codex, `← next`
  marks each vendor's next account (`→` in `headroom accounts --compact`,
  one row per account). The board records no routing. For a quick answer
  or script, `headroom limits` prints JSON from disk alone and
  `headroom --json` refreshes before printing the same document.
- **Health lines, relayed as written**: *not logged in* / *login expired*
  → `headroom login <name>`. *access token stale* → any session on that
  account refreshes it; only *login expired* calls for a login. *login
  kept in the Keychain* → this session cannot read that account's login (an
  ssh session, or a locked Keychain): `security unlock-keychain` here, and
  never a login from here, which its other sessions would ignore. Red `(dir
  says …!)` → the dir was logged in as the wrong account; `headroom login
  <name>` and approve as that email.
- **Stale figures** keep their severity colours; their caption states the age.
- **`via <machine>`** in a caption: the figures are that machine's reading,
  newer than any this machine holds (`HEADROOM_PEERS`; in JSON `usage.source`
  `"peer"` and `usage.peer`). They count as current for fifteen minutes on a
  machine that pulls; `limits` shows the last pull's and pulls nothing. An
  account expected to read `via` and reading old: the `peer[<machine>]`
  line of `headroom check` says how the last pull went.
- **Drift markers** → the vendor response changed shape; `headroom check`
  names what — on the machine the marker names, for figures read `via` it. A rolled-over window reads unknown until refreshed.
- **Where a bare launch would go, and why**: `headroom launch --dry-run` —
  one row per account with its figures, their age, how long its weekly
  window has left (`≈` when projected from the schedule), busy sessions,
  load, and why an account is left out. It starts nothing and records nothing.
- **Where launches went**: `~/.claude-accounts/launches.jsonl` (Codex's
  under `~/.codex-accounts/`), one JSON line per launch and headless
  placement — `at`, `mode`, `reason`, `chosen`, `cwd`, `session`, and on a
  line the rule chose (`auto`, `headless`) what the choice rested on:
  `age_s`, how old the chosen account's figures were; `tied`, how many
  accounts shared its load, so past 1 the weekly tie-break decided;
  `excluded`, how many it had to leave out. A launch that asked for a model
  with a limit of its own adds `model` (`Fable`), named launches too, and
  `model_pct` with `model_basis` (`stale` is a lower bound) when the account
  had a figure for it. Read it with `jq`; no command lists it.
- **A `sessions:` line** under an account counts the sessions busy on it,
  headless runs included, and the launches of the last fifteen minutes.
- **Which binary**: `headroom version` — the commit it was built from.

## Act

- **A session**: `headroom launch [-- <claude args>]` goes to the
  least-loaded account — five-hour usage plus busy sessions and recent
  launches, an account near any limit set aside, the weekly room that would
  lapse first breaking ties. `headroom launch --account <name>` is one
  session on the account named. Nothing records a choice for later
  launches. Every launch prints the account it took on stderr before
  `claude` starts (`· auto` or `· named`; `≥12%` there is a lower bound from
  old figures; `N accounts left out, login expired` on an automatic line
  means `headroom login` would bring that quota back).
- **A Fable session**: `headroom launch -- --model fable` (or any
  `--model claude-fable-…`) never runs on an account whose `Fable (7d)` is
  90% or more, or unreadable, `--account` included. The launch line adds
  that figure (`no Fable figure` for an account tried without one), and
  `--dry-run -- --model fable` shows which accounts it leaves out. With none
  left it starts nothing, exits 1, and its last line names the account whose
  Fable renews first, when, and the ways on: another model (`--model opus`),
  dropping `--account` when it says so, or the wait. Which of those to take
  is the user's call.
- **Keep an account for certain repositories**: `headroom accounts reserve
  <name> <dir>...`, one directory per repository; its worktrees come with it.
  Automatic launches and headless placements elsewhere then never choose the
  account (`--dry-run` says `excluded: reserved for …`); in those repositories
  it is ranked like any other, so it does not go first. Naming it still
  works anywhere. `headroom accounts reserve` lists what is kept;
  `--clear` drops one. A launch refused with `.reserved line …` means that file
  is damaged: `check` names it, and a launch that names its account still runs.
- **Out of quota mid-session — continue it on another account**: hand the
  user, from the session's project, `headroom launch --account <name> --
  --resume <id>` (or `-- --continue` for the newest session there), naming
  an account under 90% on `Fable (7d)` when the session runs on Fable and
  keeping its `--model`. The session's id is in its transcript's filename
  under `~/.claude/projects/<munged project path>/`, or in Claude Code's own
  `/resume`. The account named drives it from the first prompt, so the
  session's next automatic launch follows it there. Done when the session
  is running on the named account.
- **Resume, same account**: `headroom launch -- --resume <id>` from the
  session's project follows the account that last drove it while it has
  room, and moves it to the least-loaded account when it has none.
- **Renew logins before they end**: `headroom login --dry-run --json` is the
  plan — each account's `login_ends_at`, `renew` (what a bare `headroom
  login` renews: ends within a week, ended, or never made; `--within
  <days>`), and `held_reason` when this session cannot renew it. Two ways
  to renew:
  - **The user at this machine's screen**: hand them `headroom login`
    (`--all` renews every account, so they end together). Each approval
    page opens in the account's Chrome profile and needs their Authorize
    click. Done when every line reads `✓`; a `✗ … logged in as X` line
    means the wrong profile approved — hand them the closing `retry them:
    headroom login …` line. Over ssh the user opens each printed URL where
    they are and pastes back the code.
  - **No terminal, or an approver elsewhere** — the user on another
    machine, or you in a browser signed in to claude.ai as the account: run
    `headroom login start <name>` yourself. It prints JSON with `url` and
    opens nothing here. The approver opens `url`, clicks Authorize and
    copies the `code#state` the page shows; then `printf '%s\n'
    '<code#state>' | headroom login finish <name>` — the code goes on
    stdin. Done on exit 0, `state: renewed`, `login_ends_at` the new end.
    Exit 3: this call spent nothing — fix what `reason` and `problem` name
    (a code from another sign-in, a Keychain this session stopped reading)
    and run the same command again; but on `exchanging` a code already went:
    run `headroom login status <name>` until it ends. Exit 1: the sign-in is
    over — `reason` says why; `start` again, except on `outcome_unknown`:
    read `headroom login --dry-run --json` first, since the login may have
    taken. A failed ending names the holder's log: hand that path to the
    user with the `problem`. On `no_reply` run `headroom login status
    <name>`, never `start`: the code may have gone, and finishing again
    sends nothing. One sign-in per account: a second `start` returns the
    same URL; `headroom login cancel <name>` ends it.
  - **Held accounts**: *login kept in the Keychain* — this session cannot
    read the login Keychain (an ssh session, or a locked Keychain); run
    `security unlock-keychain` in it first (the Mac's password), or renew
    at the machine. *could not tell whether its login is in the Keychain*
    — `security` gave no answer; try again.
- **After a Claude Code update, or a board that looks wrong**: `headroom
  check` — PASS / FAIL / INCONCLUSIVE. FAIL names the assumption that
  broke; INCONCLUSIVE (rate limited, stale token) is not drift.
- **Add or retire a subscription**: read `../headroom-setup/SKILL.md`
  (this file's sibling) and follow it.

## Codex

`~/.codex` is the Codex primary, `~/.codex-accounts/<email>` each extra.
Everything above applies with `--vendor codex` on `launch` and
`accounts add`, except the Fable session, which is Claude Code's alone; the
board, `headroom models`, `headroom --json` and `headroom limits`
already show every vendor (`--vendor codex` for one), and every JSON account
carries `"vendor"`.

- **One session on another account**: `headroom launch --vendor codex
  --account <name> [-- <codex args>]`.
- **Out of quota mid-session**: Codex sessions are shared across its
  accounts — `headroom launch --vendor codex --account <other> -- resume`
  opens Codex's own picker for this directory (`-- resume --all` for every
  project).
- **Health lines**: *not logged in* → the printed command, which ends in
  `-- login` (Codex has no `/login`). *access token stale* / *access token
  rejected* → any Codex session on that account refreshes it. *blocked — …*
  → the vendor refuses work on that account whatever its percentages; pick
  another. *usage unknown* before headroom's first fetch is ordinary.
- **Retiring a Codex account** is by hand: `accounts remove --vendor codex`
  refuses and names the directory.

## Antigravity

The machine's one agy sign-in has its own section (`--vendor agy` on the
board, `limits` and `refresh`), named by the email its newest reading was
taken for. headroom reads it by running `agy -p /usage` and never launches
agy: hand the user `agy` itself. Its lines: *agy exited N — run agy to see
why* and *agy did not answer* → the user runs `agy` to see; *agy is using an
API key* → agy is on a key, which has no account quota. None of them calls
for a login from headroom.

Routing lives in `headroom launch` — it owns `CLAUDE_CONFIG_DIR` and
`CODEX_HOME`. The unmanaged
escape hatch, when the user asks for one, is `env -u CLAUDE_CONFIG_DIR
claude`. Flags beyond the ones above: `headroom <command> --help`, which
prints whatever the configuration says.
