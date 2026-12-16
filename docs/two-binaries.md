# Two binaries: `cbx-setuptool` and `cbx`

They are separate because provisioning needs a person at a terminal and session
management must never assume one.

| | `cbx-setuptool` | `cbx` |
|---|---|---|
| Runs on | your laptop | the box |
| Caller | a person, once per box | the master Claude session, constantly |
| Reaches the box | SSH (`--host`, `--user`) | it is on the box |
| Mode | interactive: progress, pasted sign-in code, tokens | non-interactive |
| Commands | `setup`, `auth`, `migrate`, `status`, `api` | `new`, `ls`, `kill`, `resume`, `export`, `serve`, `api-key` |

## `cbx-setuptool`

Does:
- `setup`: installs the base packages and Claude Code, plus the tools `--with` names (node, github cli, vercel cli, supabase cli, uv); installs `cbx`; signs Claude Code in (the URL prints on the laptop, the code is pasted there); authenticates gh, vercel and supabase from tokens; copies the Claude configuration directory `--path` names; with `--with-api`, installs the `cbx-api` systemd unit and issues the first key. Each step is skipped when already done.
- `auth`, `migrate`: run one part of setup on its own. `status`: reports what is installed and signed in.
- `api install|key|forward|expose|url`: installs the API service, manages keys by running `cbx api-key` on the box, prints the ssh forward command, or opens a Cloudflare quick tunnel.

Never:
- runs on the box;
- starts or manages sessions: setup ends by printing `ssh <host> cbx new master`;
- creates the machine: a droplet comes from the Deploy to DigitalOcean workflow or `doctl` ([cloud-providers/digitalocean](../cloud-providers/digitalocean/README.md));
- copies Claude configuration that `--path` did not name.

## `cbx`

Does:
- `new`, `ls`, `kill`, `resume`: wraps tmux so Claude never has to. `new` enables Remote Control and prints its URL; `ls` reconciles the session database against tmux, so a dead session reads `stopped`.
- `export skills|rules|db`: prints what the box has to stdout; `db` is tab-separated.
- `serve`: runs the HTTP API, bound to `127.0.0.1` by default ([api-server.md](api-server.md)).
- `api-key list|add|permit|rotate|revoke`: manages the keys that may call the API.

Contract:
- never reads stdin; a missing argument is an error, never a prompt;
- the exit code is the result;
- stdout is one tab-separated fact per line; errors and warnings go to stderr.

Never:
- opens a TUI or asks a question;
- attaches to a session: `resume` prints the URL and `tmux attach -t <name>` for a person to run;
- knows about SSH or other machines.

## Configuration moves both ways

- In: `cbx-setuptool migrate` pushes a laptop directory to the box.
- Out: `cbx export` reads the box from the box.
- Nothing restores an export: there is no `cbx import`.

Why each choice holds: [decision-log.md](decision-log.md).
