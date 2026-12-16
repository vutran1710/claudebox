# Using ClaudeBox

Set up a box, run sessions on it from your phone, and drive it over HTTP. What it is
for: the [README](../README.md).

- **`cbx-setuptool`** runs on your laptop and prepares a box over SSH. It is interactive:
  progress, token prompts, the Claude sign-in.
- **`cbx`** runs on the box and manages sessions. It never prompts or reads stdin and
  prints one tab-separated fact per line, since its caller is a Claude session. See
  [two-binaries.md](two-binaries.md).

## Set up a box

You need an Ubuntu machine with your SSH key on it: a droplet from the **Deploy to
DigitalOcean** workflow, or any host you can `ssh` into. Root is optional: name the user
and privileged steps run through `sudo -n`.

```bash
curl -fsSL -o cbx-setuptool \
  https://github.com/vutran1710/claudebox/releases/latest/download/cbx-setuptool-darwin-arm64
chmod +x cbx-setuptool
./cbx-setuptool setup --host <ip> --with-api          # --with-api runs cbx serve as a systemd service
./cbx-setuptool setup --host deploy@<ip> --with-api   # as a non-root user (or --user deploy)
ssh <ip> cbx new master                                # the always-on session; open its URL on your phone
```

`setup` installs the base packages, Claude Code and `cbx` (from the setuptool's own
release), signs Claude Code in through a browser, and authenticates `gh`, `vercel` and
`supabase` from tokens. Steps already done are skipped, so re-run it after a failure.

| Flag | Effect |
|---|---|
| `--with node,"github cli","vercel cli","supabase cli",uv` | Optional tools, now or in a later run. `vercel cli` needs `node`; `uv` brings Python 3.12 |
| `--path <dir>` | Copy this Claude configuration directory to the box; without it nothing is copied |
| `--cbx-version v0.10.0` · `--binary ./cbx-linux` | A pinned `cbx` release · a local build (`GOOS=linux GOARCH=amd64 go build -o cbx-linux ./cmd/cbx`) |
| `--skip-auth` · `--skip-claude-login` | Skip the token prompts · leave Claude Code signed out |

Other commands: `auth [tool]`, `migrate`, `status`, and `api install|key|forward|expose|url`.
The API binds `127.0.0.1:8091`; `api forward` prints the `ssh` command that reaches it,
`api expose` opens a public Cloudflare quick tunnel and `api url` prints its current URL.

## On your phone: sessions

```
cbx new <name> [--repo owner/repo]   start a session, print its Remote Control URL
cbx ls                                every session, and whether it is running
cbx resume <name>                     a running session's URL and attach command
cbx kill <name>                       stop it and forget it
cbx export skills|rules|db            what this box has, to stdout
```

The master session runs these itself: ask it for a session on a repository and it
answers with the URL. Sessions live in SQLite: one that dies is listed `stopped`, and its
Remote Control URL survives a tmux restart.

## Over HTTP: an AI service's backend

`cbx serve` answers on the box. Every endpoint but `/healthz` needs a bearer key from
`cbx api-key add <label> [--role <role>]` (default role `reporter`). The contract is
`openapi.yaml`, served at `/openapi.yaml` and `/openapi.json`.

| Endpoint | Does |
|---|---|
| `POST` · `GET /sessions`, `GET` · `DELETE /sessions/{name}` | Create a headless session (system prompt, model, effort, knowledge files, env, skills); list, read, delete |
| `POST /sessions/{name}/query` | Ask it; `respond_within` (required) decides between the answer now and a job |
| `GET` · `DELETE /jobs/{id}` | A query's outcome; cancel one still running |
| `GET /jobs/{id}/events` | Watch a query as it runs, as server-sent events |
| `GET /sessions/{name}/artifacts[/{path}]` | Files a query declared it would write |
| `PUT /sessions/{name}/skills/{skill}` · `PUT .../instructions` | Add a skill to one session · replace what it follows |
| `POST /sessions/{name}/command` | A slash command from the box's allowlist (`/compact`, `/model`…) |
| `GET` · `PUT /commands` | That allowlist |
| `GET /envs` · `PUT` · `DELETE /envs/{name}` | The box's env map, below |
| `POST /auth/rotate` | Replace your own key |

### Watching a query as it runs

A query that outruns its window hands back a job. Its events show what Claude is
doing in the meantime: the text it writes, and each tool it calls.

```bash
curl -N -H "Authorization: Bearer $KEY" "$BOX/jobs/$JOB/events"
```

```
id: 3
event: step
data: {"at":1797351153104,"tool":"Read","input":{"file_path":"notes.md"}}

event: end
data: {"status":"done"}
```

A client that drops the connection reconnects with the last id it read, as
`Last-Event-ID` or `?after=`, and is sent only what it missed. The answer itself is
still read from `GET /jobs/{id}`.

### Roles and env

A key's role is fixed when the key is issued. Roles live in `~/.config/cbx/cbx.yaml`:
`deny` lists files its sessions are refused (absent: the box's own guide, skills and
config; `deny: []` denies nothing), `session_env` and `query_env` the env names its
callers may set. A session's tools (MCP servers, their scripts) read who a run is for and
which API to call from that env.

```yaml
# ~/.config/cbx/cbx.yaml
env:                                  # the box's own, for every session
  API_URL: https://api.example.com
roles:
  reporter:
    session_env: [TENANT_ID, API_URL] # names a session, or an entry it takes, may set
    query_env: [USER_KEY]             # names a query may set for its own turn
```

```
PUT    /envs/preview.1234  {"API_URL": "https://api-1234.example.com"}
POST   /sessions           {"name": "t-1", "env_from": "preview.1234", "env": {"TENANT_ID": "12"}}
POST   /sessions/t-1/query {"prompt": "...", "respond_within": 0, "env": {"USER_KEY": "uk_..."}}
```

- A session's env is fixed at creation; a query's is set on that turn only and never
  stored, so an expiring credential goes there.
- A name the role does not list, or a value with a newline or NUL, is refused with `400`.
- A turn's env is the box's `env` (re-read every turn), then the query's, then the
  session's; the session's value wins.
- The env map (`~/.config/cbx/envars.yaml`, written through `/envs`) holds one entry per
  place a caller runs. `env_from` copies an entry into the session at creation, held to
  `session_env`; the session's own `env` wins on a shared name.
- Reading a session or the map shows names, never values.

More: [api-server.md](api-server.md#env-a-sessions-tools-read).

## Testing

```bash
go test ./...                # unit and integration, against real tmux and SQLite
scripts/smoke-api.sh         # the HTTP API against the signed-in Claude on this machine
scripts/smoke.sh <host>      # drive an existing box; --create makes a droplet and destroys it after
```

## Example client

[clients/python](../clients/python) holds a Python client and a terminal app that logs
every request with its status and duration. It defaults to `http://127.0.0.1:8091`: run
`cbx-setuptool api forward` first, or pass `--url`.

```bash
uv run clients/python/tui.py --key "$(ssh <ip> cbx api-key list | cut -f2)"
```

<p align="center">
  <img src="../clients/python/screenshots/01-sessions.svg" width="800" alt="The terminal client: sessions on the left, the query form with a declared artifact on the right, and every request logged with its status and duration below." />
</p>

`clients/python/claudebox.py` has no terminal-UI imports and one dependency (`httpx`):
copy it into a service as it is.
