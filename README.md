<p align="center">
  <img src="logo.svg" width="200" />
</p>

# ClaudeBox

Claude Code on a machine you own: always on, open from the Claude app on your phone,
and callable over HTTP as the engine of your own AI service.

<p align="center">
  <img src="docs/architecture.svg" width="960" alt="cbx-setuptool provisions the box from a laptop. On the box, the cbx CLI creates interactive tmux sessions reached from a phone by Remote Control, while cbx serve exposes an HTTP API driving headless claude -p sessions. Both record state in one SQLite database." />
</p>

## Key features

- **Your Claude as an API.** `cbx serve` runs headless sessions with their own rules,
  model, knowledge and skills; a question answers at once or hands back a job.
- **Watch a query as it runs.** Its text and tool calls stream as server-sent events,
  replayed to a client that reconnects.
- **Jobs and files.** Long-poll a job, cancel it mid-turn, and fetch the files it
  declared it would write.
- **Keys with roles.** A key's role decides what its sessions may read and which
  environment a caller may set; secrets reach tools as environment, never the prompt.
- **From your phone.** Interactive sessions run on the box, keep going when your laptop
  sleeps, and open in the Claude app through Remote Control.
- **One-command setup.** `cbx-setuptool` provisions any Ubuntu machine over SSH.

## Quick start

```bash
curl -fsSL -o cbx-setuptool \
  https://github.com/vutran1710/claudebox/releases/latest/download/cbx-setuptool-darwin-arm64
chmod +x cbx-setuptool
./cbx-setuptool setup --host <ip> --with-api   # any Ubuntu machine you can ssh into
ssh <ip> cbx new master                         # open the URL it prints on your phone
```

## Read next

- [docs/guide.md](docs/guide.md): set up a box, run sessions, drive the HTTP API
- [openapi.yaml](openapi.yaml): the API contract, also served by the box
- [docs/api-server.md](docs/api-server.md): how the API server works, and why
- [docs/two-binaries.md](docs/two-binaries.md): why a laptop tool and a box tool
- [docs/decision-log.md](docs/decision-log.md): choices made, and what would make each wrong
