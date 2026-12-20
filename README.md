<img src="assets/icon.svg" width="64" height="64" alt="">

# ai-head

A self-hosted hub that keeps your coding agents in sync across machines. One place to manage
**Agent Skills**, **MCP servers** and **LLM provider routing**, applied to Claude Code, Codex and
OpenCode on every Linux machine you own.

Created in [T3 Code](https://t3.codes).

## From zero to synced

1. **Start the hub.** `docker compose up -d` (data lives in the `aihead-data` volume; UI on `http://<hub>:8080`).
2. **Create your account.** The first visit shows the setup screen. There is a single owner; signup closes afterwards.
3. **Add MCP servers.** MCP servers page: add stdio or remote servers by hand or paste a `mcpServers` JSON block.
4. **Add skills.** Skills page: upload a zip/tar.gz, write one inline, or import from a git repository.
5. **Install the CLI on a machine** (Linux amd64/arm64):
   ```sh
   curl -fsSL http://<hub>:8080/install.sh | sh -s -- --login
   ```
6. **Approve the device** in the UI (Devices) by confirming the code the CLI prints.
7. **Assign per harness.** On the device page pick which skills and MCP servers each of
   `claude-code`, `codex` and `opencode` gets. Profiles let you reuse an assignment set across devices;
   per-device overrides (include/exclude) win.
8. **Repeat on your other machines.** Changes are pushed to connected CLIs immediately (SSE); the daemon also resyncs periodically.
9. **Done.** Edit something in the hub and every assigned machine follows.

## Features

- **Skill hub**: store skills (upload, inline, git with refresh), versioned by content hash, assign per device and harness, pin a version.
- **MCP gateway**: add an upstream server once, then either write it directly into each harness (local mode) or expose it
  through the hub at `/mcp` (gateway mode, tools named `<server>__<tool>`, per-tool disabling). Gateway access tokens can be
  issued for **manual clients** (Claude Desktop, Cursor, anything that speaks streamable HTTP): create a client on the MCP clients
  page, pick its servers and copy the generated snippet. The token is shown once.
- **AI proxy**: configure providers, models and routing in the hub; machines point their harness at the hub
  (`/v1/chat/completions`, `/v1/responses`, `/v1/messages`) with an `aih_key_` key. Usage is tracked per day, model and device.
- **Dashboard and activity log** for devices, sync results and usage.

## What gets written where

| | Claude Code | Codex | OpenCode |
|---|---|---|---|
| Skills | `~/.claude/skills/<name>` | `$CODEX_HOME/skills/<name>` (default `~/.codex/skills`) | `~/.config/opencode/skills/<name>` |
| MCP servers | `claude mcp add-json --scope user` (never edits `~/.claude.json` directly) | `config.toml`, inside an `# >>> aihead managed` marker block | `opencode.jsonc` if present, else `opencode.json` (`mcp.servers`) |
| AI proxy | `~/.claude/settings.json` `env.ANTHROPIC_BASE_URL` / `ANTHROPIC_AUTH_TOKEN` | `model_provider = "aihead"` + `[model_providers.aihead]` | `providers.anthropic` / `providers.openai` settings |

Notes:

- OpenCode also loads `~/.claude/skills`. If a skill is assigned to both `claude-code` and `opencode`, OpenCode's copy is skipped to avoid duplicates.
- The CLI only manages what the hub assigned to it. Foreign skills and MCP entries are never modified or deleted; a name clash is reported as a conflict and skipped.
- Before the first write to a config file the CLI saves `<file>.aihead.bak`. `aihead logout` removes what the CLI installed and restores the configs.
- Claude Code needs the `claude` binary on `PATH` for MCP changes.

## TLS (optional)

The compose file ships a Caddy reverse proxy behind the `tls` profile.

```sh
cp .env.example .env
# set AIHEAD_DOMAIN=hub.example.lan and AIHEAD_PUBLIC_URL=https://hub.example.lan
docker compose --profile tls up -d
```

The plain HTTP port stays published next to Caddy. To keep it off the network set `AIHEAD_PORT=127.0.0.1:8080` in `.env`
(the value is an `ip:port` prefix of the port mapping).

`AIHEAD_TLS=internal` (default) uses Caddy's own local CA; set `AIHEAD_TLS` to an e-mail address for Let's Encrypt
(needs a public DNS name and ports 80/443 reachable). `deploy/Caddyfile` disables response buffering so SSE and streamed AI responses work.

**Trusting the internal CA.** Export Caddy's root certificate and give it to the CLI:

```sh
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt ./caddy-root.crt
curl -fsSL --cacert caddy-root.crt https://hub.example.lan/install.sh | AIHEAD_CA_FILE=$PWD/caddy-root.crt sh -s -- --login
# or later: aihead login --server https://hub.example.lan --cacert caddy-root.crt
```

The CA path is stored in the CLI config. Use `--cacert` / `AIHEAD_CA_FILE` (installer) the same way with `curl`.

## CLI reference

| Command | |
|---|---|
| `aihead login --server URL [--name N] [--cacert FILE] [--no-daemon]` | Device-code login; installs the systemd user daemon unless `--no-daemon`. `aihead --login` is an alias. |
| `aihead sync [--dry-run] [-v]` | Apply the hub's desired state now. |
| `aihead status` | Show login and last sync status. |
| `aihead import [--harness H] [--dry-run]` | Upload skills and MCP servers found on this machine to the hub. |
| `aihead update` | Update the CLI to the hub's version. |
| `aihead daemon` | Run the sync loop in the foreground (systemd runs this). |
| `aihead logout` | Unlink the machine, remove managed items, restore configs. |
| `aihead version` | Print the version. |

Installer env: `AIHEAD_INSTALL_DIR` (default `~/.local/bin`), `AIHEAD_CA_FILE`.

## Configuration

See `.env.example`. Server variables: `AIHEAD_ADDR` (`:8080`), `AIHEAD_DATA` (`/data`), `AIHEAD_PUBLIC_URL`,
`AIHEAD_SECRET_KEY`, `AIHEAD_BIN_DIR` (`/app/bin`). Set `AIHEAD_PUBLIC_URL` when the hub is reached through a proxy or a name
other than the one in the request. The image includes `node`/`npx`, `uv`/`uvx` and `git` so gateway-mode stdio MCP servers and git skill imports work.

## Development

```sh
make web     # bun install + build the SPA into web/dist (embedded by the server)
make test    # go test ./...
make dev     # run the server locally (AIHEAD_DATA=./data AIHEAD_BIN_DIR=./dist make dev)
make build   # cross-compile server and CLI into dist/
make docker  # docker compose build, version from git describe
scripts/e2e.sh   # full end-to-end test in a throwaway compose project on :18765
```

For UI work run the Go server on `:8080`, then `cd web && bun dev`; Vite proxies `/api`, `/mcp`, `/v1`, `/dl` and `/install.sh` to it.

## Security notes

- Single owner account; protect the hub like any admin console (use TLS off the LAN).
- MCP env vars and headers, provider API keys and re-servable tokens are encrypted with AES-256-GCM using `AIHEAD_SECRET_KEY`
  or, if unset, the key generated in `/data/secret.key`. **Back this key up** together with the data volume; without it stored secrets cannot be decrypted.
- Tokens (`aih_dev_`, `aih_mcp_`, `aih_cli_`, `aih_key_`) are looked up by SHA-256 hash and can be revoked or rotated.
- The container runs as an unprivileged user (uid 10001).

## Uninstall

On each machine: `aihead logout`, then delete `~/.local/bin/aihead`. On the hub: `docker compose --profile tls down -v` (stops everything, including Caddy, and removes the data volumes).
