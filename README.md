<img src="assets/icon.svg" width="64" height="64" alt="">

# ai-head

A self-hosted hub that keeps your coding agents in sync across machines. One place to manage
**Agent Skills**, **MCP servers** and **LLM provider routing**, applied to Claude Code, Codex and
OpenCode on every Linux machine you own.

Created in [T3 Code](https://t3.codes).

## From zero to synced

1. **Start the hub.** `docker compose up -d` (data lives in the `aihead-data` volume; UI on `http://<hub>:8080`).
2. **Create your account.** Read the first-run setup code from the server log (`docker compose logs aihead`, line
   `first-run setup code: XXXX-XXXX`), then open the setup screen (`/setup`) and enter it with your username and password.
   There is a single owner; setup closes afterwards. The code is regenerated at each start until the owner exists.
3. **Add MCP servers.** MCP servers page: paste the install command from the server's docs into Add server
   (`claude mcp add ...`, `codex mcp add ...`, `gemini mcp add ...`, `code --add-mcp ...`, a server URL or a one-server
   JSON snippet) and the form fills itself; HTTP servers that answer 401 get OAuth selected. Or fill the form by hand, or
   paste a whole `mcpServers` JSON block with Paste JSON.
4. **Add skills.** Skills page: paste a [skills.sh](https://skills.sh) install command (`npx skills add owner/repo --skill name`),
   a skills.sh link, `owner/repo` or a git URL; named skills import right away, otherwise pick from the list. Or upload a
   zip/tar.gz, or write one inline.
5. **Install the CLI on a machine** (Linux amd64/arm64):
   ```sh
   curl -fsSL http://<hub>:8080/install.sh | sh -s -- --login
   ```
6. **Approve the device** by opening the link the CLI prints (`<hub>/activate?code=…`; or open `<hub>/activate` and type the
   code), check the code and approve. The machine then shows up on the Devices page.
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
- **AI proxy**: sign in to your model accounts or add provider API keys under **AI**; machines point their harness at the hub
  (`/v1/chat/completions`, `/v1/responses`, `/v1/messages`) with an `aih_key_` key. Usage is tracked per day, model and device,
  with cost from the price table.
- **MCP OAuth**: servers with auth "OAuth sign-in" are connected from their page (dynamic client registration or your own
  client ID). Providers only accept https or loopback return addresses, so a hub opened over plain http on a LAN address
  returns sign-ins to `http://127.0.0.1:<port>/api/mcp/oauth/callback`. On the hub's own machine that finishes by itself;
  from another computer, paste the address the browser ends on into the server page. With the TLS profile the provider
  returns to the hub directly.
- **Private git skills**: enter an access token in the import dialog (or put it in the URL). It is split off the URL, stored
  encrypted and used only for cloning.
- **Dashboard and activity log** for devices, sync results and usage.

## AI (CLIProxyAPI sidecar)

The hub does not route AI traffic itself. `docker compose up -d` also starts [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)
(`eceasy/cli-proxy-api`, pinned) as an internal service next to the hub. **CLIProxyAPI runs inside the stack; its port is never
exposed.** The hub writes its config, keeps its client keys in sync with the keys you create, reverse-proxies `/v1/*` to it
after checking the `aih_key_` key, and reads usage from it. If the sidecar is down, `/v1/*` answers 503 and the AI page shows its state.

- **Accounts**: AI → Accounts → sign in with a provider. Open the shown link, sign in, then paste the URL you end up on back
  into the hub (the paste step); no ports need to be reachable from the browser.
- **API keys**: AI → API keys holds provider API keys (also used for OpenAI-compatible endpoints) and the `aih_key_` keys that
  machines use. Device keys are created at login; you can add manual keys for other clients (shown once).
- **Models and prices**: AI → Models lists what the sidecar serves and lets you set aliases; the price table drives cost in the usage view.
- Any harness config stays unchanged: base URL `<hub>` (no `/v1`) plus the device key.

**Upgrading from v1:** provider keys configured in v1 are not migrated; re-enter them under AI → API keys. The price table is kept,
and devices keep working without logging in again.

## What gets written where

| | Claude Code | Codex | OpenCode |
|---|---|---|---|
| Skills | `~/.claude/skills/<name>` | `$CODEX_HOME/skills/<name>` (default `~/.codex/skills`) | `~/.config/opencode/skills/<name>` |
| MCP servers | `claude mcp add-json --scope user` (never edits `~/.claude.json` directly) | `config.toml`, inside an `# >>> aihead managed` marker block | `opencode.jsonc` if present, else `opencode.json` (`mcp.servers`) |
| AI proxy (hub `/v1`) | `~/.claude/settings.json` `env.ANTHROPIC_BASE_URL` / `ANTHROPIC_AUTH_TOKEN` | `model_provider = "aihead"` + `[model_providers.aihead]` | `providers.anthropic` / `providers.openai` settings |

Notes:

- OpenCode also loads `~/.claude/skills`. If a skill is assigned to both `claude-code` and `opencode`, OpenCode's copy is skipped to avoid duplicates.
- The CLI only manages what the hub assigned to it. Foreign skills and MCP entries are never modified or deleted; a name clash is reported as a conflict and skipped.
- Before the first write to a config file the CLI saves `<file>.aihead.bak`. `aihead logout` removes the managed entries
  and skills; it leaves the `*.aihead.bak` backups untouched (restore one by hand if you want the exact old file back).
- A config file that receives a token or MCP env/headers is tightened to mode 0600.
- Claude Code needs the `claude` binary on `PATH` for MCP changes. The daemon's systemd unit records your shell's `PATH`
  (and `CODEX_HOME`, `CLAUDE_CONFIG_DIR`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME` when set) at `aihead login`; run `aihead login`
  again after changing them.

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

## Versions and CLI self-update

The hub serves its own CLI build and every CLI updates itself to the hub's version when that is newer (semver).
`docker compose build` stamps the image with `AIHEAD_VERSION` from `.env` (default `0.1.0`), so bump it (for example
`AIHEAD_VERSION=0.2.0`) and rebuild to roll a new CLI out to your machines. `make docker` takes the version from git
instead: an exact tag `v0.2.0` becomes `0.2.0`; any other commit becomes `0.0.0-dev+<sha>`, a dev build that never
pushes or takes updates.

Pushing a tag `vX.Y.Z` runs `.github/workflows/release.yml`: it publishes the hub image to GitHub Packages as
`ghcr.io/johannso/ai-head:X.Y.Z` (and `X.Y`, `latest`; linux/amd64 and arm64) and the CLI binaries with `SHA256SUMS` to
GitHub Releases. To run a released image instead of building, set `AIHEAD_IMAGE=ghcr.io/johannso/ai-head:X.Y.Z` in
`.env` and run `docker compose pull aihead && docker compose up -d --no-build`.

## CLI reference

| Command | |
|---|---|
| `aihead login --server URL [--name N] [--cacert FILE] [--no-daemon]` | Device-code login; installs the systemd user daemon unless `--no-daemon`. `aihead --login` is an alias. Logging in again registers a new device; delete the old one in the UI. |
| `aihead sync [--dry-run] [-v]` | Apply the hub's desired state now. |
| `aihead status` | Show login and last sync status. |
| `aihead import [--harness H] [--dry-run]` | Upload skills and MCP servers found on this machine to the hub. |
| `aihead update` | Update the CLI to the hub's version. |
| `aihead daemon` | Run the sync loop in the foreground (systemd runs this). |
| `aihead logout` | Unlink the machine and remove managed items (`*.aihead.bak` backups stay). |
| `aihead version` | Print the version. |

Installer env: `AIHEAD_INSTALL_DIR` (default `~/.local/bin`), `AIHEAD_CA_FILE`.

## Configuration

See `.env.example`. Server variables: `AIHEAD_ADDR` (`:8080`), `AIHEAD_DATA` (`/data`), `AIHEAD_PUBLIC_URL`,
`AIHEAD_SECRET_KEY`, `AIHEAD_BIN_DIR` (`/app/bin`), `AIHEAD_TRUSTED_PROXIES`, `AIHEAD_CLIPROXY_URL` (sidecar URL; unset = AI proxy unconfigured), `AIHEAD_CLIPROXY_DIR` (default `$AIHEAD_DATA/cliproxy`). Set `AIHEAD_PUBLIC_URL` when the hub is reached
through a proxy or a name other than the one in the request. Behind a reverse proxy (e.g. the bundled Caddy) set
`AIHEAD_TRUSTED_PROXIES` to the proxy's address so the login rate limiter sees real client IPs (`X-Forwarded-For` is only
believed from those addresses). The image includes `node`/`npx`, `uv`/`uvx` and `git` so gateway-mode stdio MCP servers and git skill imports work.

## Development

```sh
make web     # bun install + build the SPA into web/dist (embedded by the server)
make test    # go test ./...
make dev     # run the server locally (AIHEAD_DATA=./data AIHEAD_BIN_DIR=./dist make dev)
make build   # cross-compile server and CLI into dist/
make docker  # docker compose build, version from the git tag (else 0.0.0-dev+<sha>)
scripts/e2e.sh   # full end-to-end test in a throwaway compose project on :18765
```

For UI work run the Go server on `:8080`, then `cd web && bun dev`; Vite proxies `/api`, `/mcp`, `/v1`, `/dl` and `/install.sh` to it.

## Security notes

- Single owner account; protect the hub like any admin console (use TLS off the LAN).
- MCP env vars and headers, AI provider keys and re-servable tokens are encrypted with AES-256-GCM using `AIHEAD_SECRET_KEY`
  or, if unset, the key generated in `/data/secret.key`. **Back this key up** together with the data volume; without it stored secrets cannot be decrypted.
- Tokens (`aih_dev_`, `aih_mcp_`, `aih_cli_`, `aih_key_`) are looked up by SHA-256 hash and can be revoked or rotated.
- The container runs as an unprivileged user (uid 10001).

## Uninstall

On each machine: `aihead logout`, then delete `~/.local/bin/aihead`. On the hub: `docker compose --profile tls down -v` (stops everything, including Caddy, and removes the data volumes).
