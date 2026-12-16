# The API server

<p align="center">
  <img src="architecture.svg" width="960" alt="cbx-setuptool provisions the box from a laptop. On the box, the cbx CLI creates interactive tmux sessions reached from a phone by Remote Control, while cbx serve exposes an HTTP API driving headless claude -p sessions. Both record state in one SQLite database." />
</p>

`cbx serve` runs an HTTP API whose one capability the rest of cbx lacks: send a
prompt to a session and get the answer back in one response. The session CRUD
around it exists because a query needs something to talk to.

## How a turn runs

Every query, forwarded command and priming skill is one `claude -p` process in
the session's directory:

```
claude -p --output-format stream-json --verbose --include-partial-messages \
  (--session-id <uuid> | --resume <uuid>) --permission-mode acceptEdits \
  [--settings <deny rules>] [--model <m>] [--effort <e>] \
  [--append-system-prompt <text>] -- <prompt>
```

- Print mode skips the workspace trust dialog and returns a result object and
  an exit code. The answer is the last JSON object printed; the lines before it
  feed the [events stream](#watching-a-job-get-jobsidevents).
- cbx picks the conversation id at session creation. At `turns == 0` a turn
  passes `--session-id`; after that, `--resume`.
- `--resume` failing with `No conversation found with session ID` is retried
  with `--session-id`; `--session-id` failing with `is already in use` is
  retried with `--resume`. A crash between a turn and its `turns` update heals
  on the next query.
- `turns` grows only when Claude reports `num_turns > 0` (a locally handled
  slash command does not). A result whose `session_id` differs from the one
  requested ran on another conversation: the job is `failed`.
- The prompt follows `--`, so a leading dash is not a flag.
- The child runs in its own process group, with `IS_SANDBOX=1` appended last to
  its environment. Cancelling sends `SIGTERM` to the group and `SIGKILL` 5 s
  later; a killed turn leaves a transcript `--resume` continues from.

Verified against Claude Code 2.1.236.

## Sessions

| kind | what it is | driven by | created by |
|---|---|---|---|
| `interactive` | tmux session + Remote Control URL | a human, from a phone | `cbx new` |
| `headless` | a Claude conversation id, no tmux | `claude -p`, over the API | `POST /sessions` |

- `GET /sessions` and `GET /sessions/{name}` show both kinds. Status is
  `running`/`stopped` for interactive (checked against tmux), `ready` for
  headless.
- Query, command, skills, instructions and delete answer `409` on an
  interactive session, naming Remote Control or `cbx kill`: one driver per
  conversation. Artifacts are readable on either kind.
- A headless session is a uuid between queries; there is no open or close.
- Name: 1–64 of letters, digits, `.`, `_`, `-`, starting with a letter or
  digit. A taken name is `409`. The directory is `<workspace>/<name>`; `repo`
  is cloned into it.
- `model` is checked by shape (`^[A-Za-z0-9][A-Za-z0-9._\[\]-]{0,63}$`: `opus`,
  `claude-fable-5`, `opus[1m]`), so it cannot start with a dash. `effort` is
  one of `low`, `medium`, `high`, `xhigh`, `max`; a query may override it for
  its own turn.
- Every session runs `acceptEdits`, set by the server, never the caller,
  because under `bypassPermissions` deny rules are ignored and `manual` needs
  someone present.
- System prompt, model, effort, context and env are fixed at creation. There
  is no endpoint to change the system prompt: Claude Code fixes it at the first
  turn and ignores a changed one on resume.

### What a session reads

| what | lands in | read |
|---|---|---|
| `system_prompt` | `--append-system-prompt` (append: the box's `CLAUDE.md` still applies) | fixed at the first turn |
| `context` | copied into `<dir>/CLAUDE.md` at creation | every turn |
| `PUT /sessions/{name}/instructions` | `<dir>/.claude/CLAUDE.md`; empty body removes it | every turn |

`context` names files under the box's `~/.claude` (what `cbx-setuptool migrate`
fills), e.g. `["domains/billing.md", "clients/northwind.md"]`; cbx gives the
layout no meaning. Each path is resolved before the session exists: empty,
escaping, absent, or a directory is `400`. The files are copied, so the
directory records what the session knew, between `<!-- cbx:context -->`
markers: an existing `CLAUDE.md` is kept, and a second write replaces the
block. Instructions never touch that block.

### Skills

`PUT /sessions/{name}/skills/{skill}` writes the body to
`<dir>/.claude/skills/<skill>/SKILL.md`. `{skill}` must match
`^[a-z0-9][a-z0-9-]{0,63}$`: validated, never sanitised.

`skills` on `POST /sessions` (e.g. `"skills": ["inline", "testing"],
"respond_within": "3m"`) primes the session: each runs as `/name`, one turn
each, in order.

- A reference matches `^[a-z0-9][a-z0-9:_-]{0,63}$`; `plugin:skill` names a
  plugin's skill. `respond_within` is required with `skills`.
- Before its turn a skill must be on disk (`skills/<name>/SKILL.md` or
  `commands/<name>.md` under `~/.claude` or `<dir>/.claude`, or under the
  plugin's path in `~/.claude/plugins/installed_plugins.json`; a plugin whose
  path is not found counts as installed). A missing one fails without a turn.
- Priming stops at the first failure.
- The answer is `201` either way, with `priming: {job, status, invoked,
  error?, poll?}`; `status` is `done`, `failed`, `cancelled`, or `running` with
  `poll`. A session whose priming failed exists and works.
- Priming holds the session's job slot, so a query during it gets `409`.

### Deleting

`DELETE /sessions/{name}` cancels a running query, deletes the transcript
(`~/.claude/projects/<escaped-dir>/<uuid>.jsonl`, the dir's real path with
`/`, `.`, `_` turned into `-`), and drops the artifact register and the row. The
session directory stays: the transcript is the session, the directory is the
work.

## Env a session's tools read

Claude Code starts MCP servers as children of the turn's process, so
environment reaches a session's tools without passing through the model.

| layer | set by | lives | names allowed |
|---|---|---|---|
| box | `env:` in `cbx.yaml` | re-read every turn | any |
| session | `env` / `env_from` on `POST /sessions` | stored with the session | the role's `session_env` |
| query | `env` on a query | that turn only, never stored | the role's `query_env` |

- Applied box, then query, then session: the session's value wins over both.
- Commands and priming turns get no query layer.
- A name the role does not list, a name not matching `^[A-Z][A-Z0-9_]{0,63}$`,
  or a value with a newline, CR or NUL is `400`, not dropped. An absent list
  permits nothing. `IS_SANDBOX=1` comes after every layer.
- `GET /sessions/{name}` shows env names, never values.

The env map, `~/.config/cbx/envars.yaml`, holds named entries (e.g. one per
deployment of a caller). It is separate from `cbx.yaml` because the API writes
it; any key may.

- `GET /envs` → `{path, envs: {entry: [names]}}`, names only.
- `PUT /envs/{name}` takes a JSON object of at least one variable; the entry
  name follows the session-name rule.
- `DELETE /envs/{name}` → `204`, or `404`.
- `env_from: "<entry>"` on `POST /sessions` copies the entry into the session
  at creation (later edits reach only new sessions), held to `session_env`;
  the session's own `env` overrides it. Empty or unknown is `400`.

## Endpoints

All but `/healthz` need `Authorization: Bearer <key>`. Errors are
`{"error": "<what to do next>"}`.

```
GET    /healthz                          no auth → {status, version}
GET    /openapi.yaml · /openapi.json     this API's description
POST   /auth/rotate                      → {label, api_key}
GET    /commands                         → {path, version, commands}
PUT    /commands                         replace the commands section
GET    /envs · PUT|DELETE /envs/{name}   the env map
POST   /sessions                         {name, repo?, system_prompt?, model?, effort?,
                                          context?, env?, env_from?, skills?, respond_within?}
GET    /sessions · /sessions/{name}      either kind
DELETE /sessions/{name}
POST   /sessions/{name}/query            {prompt, respond_within, env?, effort?, artifacts?}
POST   /sessions/{name}/command          {command, respond_within?, artifacts?}
PUT    /sessions/{name}/skills/{skill}   SKILL.md body, max 1 MiB
PUT    /sessions/{name}/instructions     .claude/CLAUDE.md body, max 1 MiB
GET    /sessions/{name}/artifacts[/{path}]
GET    /jobs/{id}?respond_within=        poll or long-poll
GET    /jobs/{id}/events                 server-sent events
DELETE /jobs/{id}                        cancel or discard
```

`openapi.yaml` (repo root) is embedded and served behind the key; a test checks
it against the route table both ways.

## Query and respond_within

```
POST /sessions/api-work/query
{ "prompt": "what changed in the store?", "respond_within": "90s" }
```

| outcome | status | body |
|---|---|---|
| answered in the window | `200` | `{job, status: "done", answer, session_id, turns, duration_ms}` |
| failed in the window | `502` | `{job, status: "failed", error, answer}` |
| window closed first | `202` | `{job, status: "running", poll: "/jobs/<id>"}` |
| a job already running | `409` | |

`respond_within` is how long the caller will wait, not a timeout: the turn
keeps running past it and its answer lands in the job.

- Required on a query; omitted is `400`. A number of seconds (`90`, `"90"`) or
  a Go duration (`"5m"`). `0` returns `202` at once.
- At most 15 minutes; above that, or negative, is `400`, never clamped.
- Clients must handle both `200` and `202`.
- The server's `WriteTimeout` is 16 minutes, above the ceiling;
  `ReadHeaderTimeout` is 10 s.

## Jobs

A query, forwarded command or priming run is a job: id `j_<uuid>`, a row in
`sessions.db`.

| status | means |
|---|---|
| `running` | in flight |
| `done` | answered |
| `failed` | Claude failed, or the turn ran on another conversation |
| `cancelled` | `DELETE /jobs/{id}`, or its session was deleted |
| `interrupted` | the server restarted while it ran |

- One running job per session, enforced by a unique index; a second gets `409`.
- `expires_at` is creation + 1 hour. A finished job past it is `404` at once;
  the janitor deletes it and its events every 10 minutes. A running job is
  never swept.
- On start the server marks every `running` job `interrupted`, freeing the
  index.
- `GET /jobs/{id}` → `{job, session, status, answer?, error?, expires_at}`.
  Optional `?respond_within=` (same format and ceiling) waits until the job
  ends or the window closes. Hanging up does not stop the turn.
- `DELETE /jobs/{id}` cancels a running job (marked `cancelled`), deletes a
  finished one with its events, and answers `200` for an unknown one.

### Watching a job: GET /jobs/{id}/events

```
id: 1
event: text
data: {"at":1797351152792,"delta":"Checking the alarms"}

id: 2
event: step
data: {"at":1797351153104,"tool":"mcp__api__alert_history","input":{"start":"2026-12-07T00:00:00Z"}}

event: end
data: {"status":"done"}
```

- `text`: a piece of text Claude writes. `step`: a tool call it decided on,
  with its whole input. `end`: how the job finished, with no `id`. Thinking and
  partial tool input are not events.
- `id` counts from 1 within the job; `at` is epoch ms when the turn produced it.
- Events are stored with the job, so a late or reconnecting client gets what
  it missed first. Resume after an id with `Last-Event-ID`, or `?after=` where
  a header cannot be set.
- `?respond_within=` closes the stream after that long, with no `end`.
- The stream lifts the write deadline and lasts as long as the job. An unknown
  job is `404`.

## Commands

`POST /sessions/{name}/command {"command": "/model sonnet"}` runs a slash
command only if the `commands:` section of `cbx.yaml` declares it. Print mode
reports `is_error: false` for every slash command, unknown ones included, so
the gate is a list.

```yaml
commands:
  - name: /clear
    effect: rotate-session
  - name: /model
    effect: forward
    requires_args: true
```

| field | meaning |
|---|---|
| `name` | starts with `/`, unique |
| `effect: forward` | run like a query: `respond_within` required, same responses |
| `effect: rotate-session` | cbx assigns a new conversation id and resets `turns`; no process runs; → `{command, effect, session_id}` |
| `requires_args` | the bare command is `400` (bare `/model` only prints usage) |

- An undeclared command is `400`.
- `/clear` must be `rotate-session`: forwarded, it reports success, forks a new
  id and leaves the transcript intact.
- The file is read per request; a malformed one is `500`, never the default.
- `PUT /commands` (YAML or JSON, max 1 MiB) validates, then replaces only the
  `commands` section; roles stay, comments are lost.
- The list guards against mistakes, not attackers: any key can send any prompt.

## Artifacts

Only files a request declared can be fetched.

```
POST /sessions/x/query   { "prompt": "…", "respond_within": "5m", "artifacts": ["report.html"] }
GET  /sessions/x/artifacts               → {artifacts: [{path, job, size, sha256, created_at, expires_at}]}
GET  /sessions/x/artifacts/report.html   → the bytes
```

- Declared paths are checked before the turn: one escaping the session
  directory is `400`.
- When the turn ends `done`, each declared path that is a regular file is
  registered with size and SHA-256; one never written is simply absent.
- Containment is re-checked, symlinks resolved, on every fetch.
- Never declared, expired, or gone from disk: all `404`. Over 25 MiB: `413`.
- TTL 4 hours, for the registration and the file: the janitor unlinks expired
  files after resolving them inside the session again. Nothing undeclared is
  ever removed.

## Keys and roles

Keys are rows in `sessions.db` (label, value, role, created_at), managed with
`cbx api-key`. Roles live in `~/.config/cbx/cbx.yaml`, edited over ssh. Keys
are not in `cbx.yaml` because `PUT /commands` writes that file.

- A key is `cbx_live_` + base64url of 32 random bytes, stored in the clear
  (whoever reads the database is root on a single-tenant box).
- A presented key is compared with `subtle.ConstantTimeCompare` against every
  row, without stopping at a match.
- Keys and roles are read per request; changes apply to the next one.
- No or unknown key: `401`. Missing or undefined role: `403`. `cbx.yaml` that
  does not parse: `500`.

```yaml
roles:
  reporter:
    session_env: [TENANT_ID, API_URL]
    query_env: [USER_KEY]
    deny: ["Write(//${HOME}/.claude/**)", "Edit(//${HOME}/.claude/**)",
           "Write(//${HOME}/.config/cbx/**)", "Edit(//${HOME}/.config/cbx/**)"]
```

- `deny` is Claude Code permission rules, written per key to
  `~/.local/state/cbx/permissions/<label>.json` and passed with `--settings`.
- An absent `deny` gets the four rules above; `deny: []` denies nothing.
  `${HOME}` is the server user's home. A `permissions:` section (the old name)
  is read as roles.
- `cbx.example.yaml` ships `reporter`, `readonly` and `unrestricted`.

On the box: `cbx api-key list`, `add <label> [--role r]` (default `reporter`,
checked against `cbx.yaml`), `permit <label> --role r`, `rotate <label>`,
`revoke <label>`.

**Rotation.** `POST /auth/rotate` (the calling key), `cbx api-key rotate
<label>` and `cbx-setuptool api key rotate <label> --host <ip>` each replace
the value and keep the role. The old value fails on the next request; there is
no grace period.

## Running it

`cbx serve [--addr 127.0.0.1:8091] [--detach | --stop]`

On start it takes the lock, ensures the workspace, adopts a pre-roles
`~/.local/state/cbx/api-key` file as key `migrated`, marks running jobs
`interrupted`, starts the janitor, and prints one fact per line (`workspace`,
`claude`, `interrupted`, `addr`, `pid`, `config`). On `SIGINT`/`SIGTERM` it shuts down
with a 5 s grace.

| where | how |
|---|---|
| box | systemd unit `cbx-api` (`Type=simple`, `Restart=on-failure`, `KillMode=control-group` so query children die with it) |
| Docker | `CMD ["cbx", "serve"]`; never `--detach`, since a PID 1 that exits stops the container |
| no supervisor | `cbx serve --detach` |

- `--detach` re-execs the binary with `Setsid` (so it survives ssh closing),
  stdin from `/dev/null`, output to `~/.local/state/cbx/serve.log`. It refuses
  if a server holds the lock, and prints `pid`, `addr`, `log`.
- `~/.local/state/cbx/serve.lock` is held with `flock` for the server's life
  and records its PID; the kernel frees it however the process dies.
- `--stop` sends `SIGTERM` to the server's process group, `SIGKILL` after 5 s;
  nothing running is success.
- Nothing restarts a detached server.
- It logs to stderr (the journal under systemd, `serve.log` detached), one
  `slog` text line each: `job start` and `job end` per job, `claude stderr` for
  every line Claude writes there, `job output` for the last 20 lines of a failed
  job (300 characters each), and `request` per guarded request with the key's
  label. No prompt, answer or key is logged. On the box:
  `sudo journalctl -u cbx-api`.
- State lives in `~/.local/state/cbx/` (`sessions.db`, `permissions/`,
  `serve.lock`, `serve.log`), config in `~/.config/cbx/`; `XDG_STATE_HOME` and
  `XDG_CONFIG_HOME` move them.

## Exposure and setup

The server binds `127.0.0.1:8091`: over plain HTTP a public listener would
send the key, prompts and answers in cleartext.

- `cbx-setuptool api forward --host <ip>` prints the `ssh -N -L` command; for a
  machine with ssh to the box.
- `cbx-setuptool api expose --host <ip>` installs `cloudflared` (not part of the
  default install) and a `cbx-tunnel` unit running a Cloudflare quick tunnel:
  HTTPS, no account, a hostname that changes on every restart. `api url` prints
  the current one. The key is then the only protection; `expose` says so.

```
cbx-setuptool setup --host <ip> --with-api
cbx-setuptool api install --host <ip>
cbx-setuptool api key list|add|permit|rotate|revoke [label] [--role r] --host <ip>
```

`--with-api` and `api install` upload `cbx.yaml` (the embedded
`cbx.example.yaml`, never over an existing `cbx.yaml` or legacy
`commands.yaml`), install and start `cbx-api`, and print a key, issuing one
labelled `setup` with role `reporter` if the box has none. `api key` runs
`cbx api-key` over ssh. `cbx-setuptool status` reports whether `cbx-api` runs.

## Schema

| table | columns |
|---|---|
| `sessions` (API columns) | `kind` (default `interactive`), `claude_session_id`, `system_prompt`, `permission_mode`, `model`, `effort`, `context`, `env`, `turns` |
| `jobs` | `id`, `session_name`, `status`, `prompt`, `answer`, `error`, `created_at`, `expires_at`; unique index `one_running_per_session` on `session_name` where `status = 'running'` |
| `job_events` | `job_id`, `seq`, `kind`, `data`, `at` (epoch ms); key `(job_id, seq)` |
| `artifacts` | `session_name`, `path`, `job_id`, `size`, `sha256`, `created_at`, `expires_at`; key `(session_name, path)` |
| `keys` | `label` (key), `value` (unique), `permission` (the role name), `created_at` |

Columns are added with `ALTER TABLE … ADD COLUMN`, ignoring "duplicate column
name"; rows from before the API are `interactive`.

## Packages

| package | owns |
|---|---|
| `internal/api` | routes and auth (`api.go`, `keys.go`), sessions, query and command, jobs and events, priming, context, env map, artifacts, `/commands`, OpenAPI, `serve.go`, `detach.go` |
| `internal/claude` | argv (pure), exec, result and event parsing, skill lookup |
| `internal/store` | sessions, jobs, events, artifacts, keys |
| `internal/boxconfig` | `cbx.yaml` (roles, commands, env) and `envars.yaml` |
| `cmd/cbx` | `serve`, `api-key` |
| `cmd/cbx-setuptool` | `setup --with-api`, `api install\|key\|forward\|expose\|url` |
