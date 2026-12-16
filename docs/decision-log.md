# Decision log

Decisions in force. Each states what is decided, the constraint behind it, and
what would make it wrong.

## Session store

**SQLite through `modernc.org/sqlite`.**
- Why: releases build `CGO_ENABLED=0` for linux and darwin, amd64 and arm64 (`.github/workflows/release.yml`); a cgo driver breaks that.
- Wrong if: the box needs a driver feature modernc lacks, or binary size starts to matter.

**SQLite, not a JSON file.**
- Why: the master session and a person over SSH run `cbx` at once; a read-modify-write over JSON loses updates.
- Wrong if: `cbx` ever has a single writer.

**Pragmas (`busy_timeout(5000)`, `journal_mode(WAL)`) go in the DSN, not an `Exec`.**
- Why: `database/sql` pools connections, and an `Exec` pragma reaches only the connection that ran it.
- Wrong if: the store stops pooling connections.

**The database is `$XDG_STATE_HOME/cbx/sessions.db` (default `~/.local/state/cbx/sessions.db`).**
- Why: session rows are generated state that `cbx ls` reconciles against tmux, not configuration.
- Wrong if: it holds data nothing can rebuild. It already holds API keys and jobs (`internal/store/keys.go`, `jobs.go`).

## Sessions

**`tmux.Client.Start` refuses to replace a running session.**
- Why: replacing it destroys work in progress; `resume` reaches it, `kill` removes it.
- Wrong if: a caller needs restart-in-place as one step.

**`Kill` of an absent session succeeds; `store.Get` of an absent name returns `(nil, nil)`.**
- Why: agents ask about absent sessions routinely, and an error for the normal case forces error handling on every caller.
- Wrong if: a caller must tell "was running" from "already gone".

**`cbx kill` removes the session's record but never its project directory.**
- Why: the directory holds the work; a later `cbx new` with the same name reuses it.
- Wrong if: directories pile up with nothing reusing them.

**The command a session runs is injectable (`WithCommand`, `WithRunner`).**
- Why: tests drive real tmux with a cheap command instead of Claude Code, so `cbx` is testable on a laptop.
- Wrong if: tests need behaviour only Claude Code shows.

**`cbx new` runs `claude --dangerously-skip-permissions`, as the named constant `autonomousClaude`; `WithPermissionPrompts()` turns it off.**
- Why: sessions are driven from a phone, so a permission prompt has nobody to answer it and the session stalls.
- Wrong if: the box hosts sessions for anyone but its owner. API sessions are separate: they run `acceptEdits` under their key's role, and `bypassPermissions` cannot be a role.

**Every tmux command exports `IS_SANDBOX=1`; sessions run as the user the box was provisioned with, with no identity switching.**
- Why: Claude Code refuses `--dangerously-skip-permissions` as root unless `IS_SANDBOX=1` says the machine is isolated.
- Wrong if: the box runs anything besides these sessions, or for anyone but its owner.

**Remote Control is enabled by driving the pane (`EnableRemoteControl`).** It presses Enter on each startup prompt (folder trust included), waits for the input line, sends `/remote-control` and Enter as two `send-keys` 2 s apart, re-asks every 15 s, and gives up after 60 s.
- Why: `cbx new` creates the folder, so the trust prompt appears every time; Enter sent with the text arrives before the slash command registers; keys sent while Claude boots are lost.
- Wrong if: Claude Code changes the prompt or input-line text that `startupPrompts` and `isReady` match.

**`cbx new` checks `claude auth status` before waiting for a URL.** Signed out, it warns on stderr naming `cbx-setuptool setup`, keeps the session, and exits 0.
- Why: a signed-out session never produces a URL, it is still usable over `tmux attach`, and a failed exit leaves an agent unsure whether to retry.
- Wrong if: a session without a URL is useless to every caller.

**`cbx` output is tab-separated, one fact per line; there is no `--json`.**
- Why: the caller is an agent with a shell, and `cut -f2` / `awk -F'\t'` need no parser.
- Wrong if: a caller needs nested data.

## Input safety

**A value that reaches a program's option parser goes after `--` through `exec.Command`, or is validated; quoting alone is never the defence.**
- Why: quoting makes a value one argv element, and that element can still be an option (`git clone --upload-pack=<cmd>` runs `<cmd>`).
- Where: `git clone -- url dir` and `RepoURL` (`internal/workspace`), ssh host and user (`validate` in `internal/setuptool/remote.go`), `scp -s` paths, the release tag (`FetchCBX`), `--model` (`internal/api/sessions.go`).
- Wrong if: never; the rule follows from how option parsers work.

**Tool tokens reach the box on stdin, never in argv.** Each tool has one recipe in `SupportedTools`: `gh auth login --with-token`; `supabase login --token "$(cat)"`; vercel's `auth.json` written with `printf` under `umask 077`. A verify command runs after each login. Claude Code is not in the table. Exported `GH_TOKEN`/`GITHUB_TOKEN`, `VERCEL_TOKEN`, `SUPABASE_ACCESS_TOKEN` are used without asking.
- Why: argv is visible in the box's process table and lands in shell history; without a verify, a bad token looks like success.
- Wrong if: the process table and shell history are private to one user.

## Provisioning

**`cbx-setuptool` prints line-by-line progress (`✓ · ✗`), not a full-screen TUI.**
- Why: setup reads the sign-in code and tokens from stdin line by line, so it works from a terminal or a pipe, for a flow watched once per box.
- Wrong if: setup grows concurrent steps or output that updates in place.

**`Step.Run` runs `Check` again after `Do`, whatever `Do` returned.** A failing `Do` whose `Check` then passes counts as success.
- Why: installers exit 0 having installed nothing, and exit non-zero on harmless warnings.
- Wrong if: every installer reports its result reliably.

**A step that puts a binary on the PATH checks it with `onDefaultPath`, without the tool-PATH prefix.** Tools therefore land on the default PATH: the npm prefix is `/usr/local`, and `claude`, `uv` and `supabase` are linked or installed into `/usr/local/bin`.
- Why: `ssh box <bin>` reads no rc file, so `$HOME/.local/bin` is invisible to it.
- Wrong if: every caller prepends the tool PATH.

**`sqlite3` is not installed.**
- Why: nothing needs it; the driver is pure Go and `cbx export db` reads the database.
- Wrong if: someone needs ad-hoc SQL on the box.

**`cbx` comes from the release matching `cbx-setuptool`'s own version, downloaded by the box.** A dev build takes the latest release; `--cbx-version` pins one; `--binary` uploads a local build instead and wins over both.
- Why: both binaries are built from one commit, so a matched pair never configures a command the installed `cbx` lacks; the box already downloads its other tools directly.
- Wrong if: boxes routinely run unpublished builds; then upload becomes the default rather than a second downloader.

**`InstallCBX` checks the ELF magic before uploading.**
- Why: a darwin build on a linux box fails later as "cannot execute binary file", far from the cause.
- Wrong if: boxes stop being linux.

## Copying Claude configuration

**Nothing is copied unless `--path` names a directory.** `migrate` requires it, `setup` copies nothing without it, and `Plan("")` refuses.
- Why: the obvious default, `~/.claude`, is personal, and a box may be shared.
- Wrong if: boxes are provisioned unattended at scale; then a config file names the directory once, never a fallback.

**`--filter` names what travels.** The default is `skills`, `agents`, `rules`, `settings.json` and the two plugin manifests. `Plan` resolves the filter locally before any network call.
- Why: a machine may keep more than one Claude directory; a bad entry fails at once rather than after an ssh timeout.
- Wrong if: the box needs caches, transcripts or plugin bundles, which it re-fetches today.

**Symlinked files are copied as their targets; directory links are not descended.** Each entry reports its file count, and setup prints `✗` for zero.
- Why: configuration directories often link into a dotfiles repository, and a copy of nothing must not look like success.
- Wrong if: a directory links to things not meant to leave the laptop; `--filter` is the answer then.

**`settings.json` is rewritten on the way.** Home paths are remapped, and a hook or status line whose command (any segment of it, shell builtins aside) calls a binary the box lacks is dropped and reported.
- Why: verbatim, those hooks fire and fail on every edit inside every session.
- Wrong if: settings stop naming local paths and binaries.

## Process

**A change is done only after local integration tests and `scripts/smoke.sh` against a real droplet.** Test droplets are destroyed when the work ends; the `claudebox` droplet is never modified or destroyed.
- Why: fakes cannot model a shell, a PATH, or an installer that exits 0 having done nothing.
- Wrong if: the integration suite models those faithfully.

**Commits name their paths (`git commit --only <paths>`).**
- Why: `git add -A` has swept other agents' in-flight work into unrelated commits.
- Wrong if: one writer per worktree is guaranteed.
