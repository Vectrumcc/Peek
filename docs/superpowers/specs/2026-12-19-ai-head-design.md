# ai-head — design

Self-hosted, single-user hub that manages **Agent Skills**, **MCP servers** and an **AI proxy** for coding-agent
harnesses across multiple Linux machines, plus a small CLI (`aihead`) that keeps each machine in sync.

## Why

Today every harness on every machine is configured by hand: copying skill folders, pasting MCP JSON into three
different config formats, repeating it per computer, and drifting. ai-head makes one web UI the source of truth and
the machines follow it.

## Goals (v1)

- `docker compose up` → create owner account → add MCPs and skills in the UI.
- `curl http://hub:8080/install.sh | sh` installs the CLI; `aihead login` (or `--login`) registers the machine as a
  **device** via a browser-approved device-code flow.
- Per device, per harness (Claude Code, Codex, OpenCode) choose which skills and MCPs it gets. A background service
  applies changes within seconds (push) or ≤5 min (poll fallback).
- **Profiles** (named bundles of skills + MCPs per harness) assignable to devices, with per-device overrides.
- **MCP gateway**: one aggregated streamable-HTTP MCP endpoint per device+harness / per client, exposing only allowed
  servers and tools; tool names namespaced `server__tool`; live updates via `tools/list_changed`.
- **Hybrid MCPs**: each MCP is `remote` (hub runs/proxies it; stdio servers run inside the container) or `local`
  (CLI writes the raw stdio config into the harness on that machine, e.g. filesystem/playwright).
- **Manual clients**: UI-created name + bearer token + gateway URL + copy-paste config snippets; MCP/tool access is
  editable and takes effect live. No CLI needed.
- **Skills** from: folder/zip upload, git repo (scan for `SKILL.md`, import selected, auto-poll for updates,
  "update now"), or a built-in editor. Content-hash versions; optional per-device pin.
- **Import**: `aihead import` uploads unmanaged local skills/MCPs to the hub.
- **AI proxy** (API-key router): providers (OpenAI, Anthropic, any OpenAI-compatible) with keys stored encrypted;
  `/v1/chat/completions`, `/v1/responses`, `/v1/models` (OpenAI) and `/v1/messages` (Anthropic) passthrough routed by
  model name/alias with ordered fallback; usage + cost logging and charts; per-device proxy keys; optional per-device,
  per-harness "point this harness at the proxy".
- **Safety**: CLI only touches what it installed (manifest); backs up every harness config file before its first
  write; `aihead status` and `aihead sync --dry-run` show the diff.
- Activity log (syncs, MCP tool calls, proxy requests).
- CLI self-update from the hub.
- Optional TLS via a Caddy compose profile.

## Non-goals (v1)

- Multiple users / RBAC (data model keeps a `user_id` so it can come later).
- OAuth for upstream MCPs (API keys / headers / env only) — v2.
- Subscription-OAuth reuse (Claude Max / ChatGPT logins) in the AI proxy; cross-protocol translation
  (OpenAI ⇄ Anthropic) — v2.
- macOS / Windows CLI; harnesses other than the three; project-level (per-repo) installs.
- MCP resources/prompts through the gateway (tools only in v1).

## Anti-goals

- The CLI must never delete or overwrite skills/MCP entries it did not create.
- Secrets never stored in plaintext in the DB; remote-mode MCP secrets never leave the hub.
- No hard dependency on the internet beyond what the user's MCPs/providers need (binaries served by the hub).

## Approaches considered

1. **Pure gateway** — every MCP runs in the hub. Simple, but breaks MCPs that need the local machine.
2. **Pure config-sync** — CLI writes raw MCP configs everywhere. No gateway value, secrets spread to every machine,
   no live access edits for manual clients.
3. **Hybrid (chosen)** — per-MCP mode. Gateway for anything that can run centrally, local config for machine-bound
   tools. Approved by the user.

## Architecture

Single Go module, two binaries, one React SPA embedded into the server binary. One container.

```
cmd/aihead-server      HTTP server: REST API, SPA, MCP gateway, AI proxy, device flow, binary downloads
cmd/aihead             CLI: login, sync, daemon, status, import, update, logout
internal/protocol      wire types shared by server and CLI (desired state, device flow)
internal/server/...    store (SQLite), auth, api, skills, mcpgw, aiproxy, events (SSE hub), crypto
internal/cli/...       harness adapters, sync engine, manifest, daemon (systemd user unit), selfupdate
web/                   Vite + React + TypeScript + shadcn/ui + TanStack Query + React Router
deploy/Caddyfile, Dockerfile, docker-compose.yml, .env.example
```

- **Storage**: SQLite via `modernc.org/sqlite` (pure Go, no cgo), single `/data` volume. Skill version blobs as
  `tar.gz` under `/data/skills/<skill>/<hash>.tar.gz`. Embedded SQL migrations.
- **Secrets**: AES-256-GCM with a key from `AIHEAD_SECRET_KEY`; if unset, generated once into `/data/secret.key`.
- **Auth (UI)**: first-run `/setup` creates the owner (bcrypt); then signup closes. HttpOnly session cookie;
  CSRF via SameSite=Strict + custom header check on mutating requests.
- **Device flow**: CLI `POST /api/device/code` → `{device_code, user_code, verification_uri}`; opens browser to
  `/activate?code=XXXX-XXXX`; owner approves (can rename device, choose profile); CLI polls `/api/device/token` →
  long-lived device token (stored hashed server-side; client-side in `~/.config/aihead/config.json`, 0600).
- **Desired state**: `GET /api/agent/state` (device token) returns, per harness: skills (name, hash, download URL),
  MCP entries (gateway entry with URL + per-device-per-harness scoped MCP token, plus raw local-mode entries with
  decrypted env), and AI-proxy settings (base URL + device proxy key) if enabled. Effective set =
  profile items ∪ device includes − device excludes, filtered to harnesses detected on the device.
- **Push**: `GET /api/agent/events` SSE; server emits `state-changed` when anything affecting that device changes.
  Daemon also polls every 5 min and heartbeats; CLI reports sync results (`POST /api/agent/report`) shown in the UI.
- **CLI sync**: downloads skill tarballs into `~/.local/share/aihead/skills/<name>/<hash>/`, copies into each
  harness's skills dir, writes MCP entries via adapter; manifest in `~/.local/share/aihead/manifest.json` tracks
  every file/entry it owns. Name conflicts with unmanaged items are skipped and reported, never overwritten.
- **Harness adapters** (`internal/cli/harness`): detect, skillsDir, apply/remove MCP entries, set/unset AI proxy.
  Exact paths/formats per harness are recorded in the plan (verified against current docs).
- **Daemon**: `aihead login` installs and enables `~/.config/systemd/user/aihead.service` running `aihead daemon`.
- **MCP gateway**: official Go MCP SDK (`github.com/modelcontextprotocol/go-sdk`). Hub keeps one upstream session
  per enabled remote-mode MCP (stdio child process or HTTP client), lazily started, restarted on failure, tool lists
  cached. Downstream `/mcp` (streamable HTTP, bearer token = device-harness MCP token or client token) builds a
  per-token view: allowed servers → tools minus disabled tools, prefixed `server__tool`. Access changes notify open
  sessions with `tools/list_changed`. Tool calls logged to activity (name, duration, status — no payloads).
  Container image ships `node`/`npx` and `uv`/`uvx` so typical stdio MCPs run in the hub.
- **AI proxy**: `/v1/*` authenticated by proxy keys (manual or per-device). Model → provider via model list and
  aliases; same-protocol passthrough with streaming; fallback to next provider on 5xx/429/connect errors before
  any bytes are streamed; usage parsed from responses/SSE; cost from editable per-model prices.
- **Install**: `/install.sh` downloads `/dl/aihead-linux-{amd64,arm64}` (cross-compiled into the image) to
  `~/.local/bin/aihead`; `sh -s -- --login` runs login immediately with the hub URL baked in.
- **TLS**: `docker compose --profile tls up` adds Caddy (`AIHEAD_DOMAIN`; `tls internal` for LAN); CLI supports
  `--ca-file` for a private CA.

## UI

Sidebar: Dashboard · Devices · Skills · MCP Servers · Clients · Profiles · AI Proxy · Activity · Settings.

- **Dashboard**: counts, devices online/offline, last syncs, sync errors, proxy usage sparkline, "get started"
  checklist mirroring the 0→1 flow (add MCP, add skill, install CLI with copyable command).
- **Devices**: list (status, harnesses, last seen, CLI version). Detail: profile selector, per-harness tabs with
  skill and MCP toggles (inherited-from-profile vs override shown), AI-proxy toggle per harness, last sync report,
  "sync now", revoke.
- **Skills**: list with source badges and "used on N devices". Add: upload / git (scan + pick) / new in editor.
  Detail: file tree + editor (inline skills), versions, source status, update now.
- **MCP Servers**: list with mode/transport/health. Add form or paste `mcpServers` JSON. Detail: test connection,
  tool list with per-tool toggles, env/headers (masked), where used.
- **Clients**: name, token (shown once), allowed MCPs + tools, config snippets for Claude Code / Codex / OpenCode /
  generic.
- **Profiles**: name + per-harness skill/MCP matrix.
- **AI Proxy**: providers, models & aliases & prices, keys, usage charts (requests, tokens, cost by model/device).
- **Activity**: filterable log. **Settings**: hub URL (used in install command/snippets), git poll interval,
  password change.

## Testing

Go unit tests for assignment resolution, crypto, skill packaging/git scan, adapters (temp HOME, golden files),
manifest safety, device flow, gateway (in-process fake MCP upstream), proxy (fake providers, streaming, fallback).
Frontend: type-check + build. An end-to-end script brings up the compose stack, logs in a CLI under a temp HOME,
assigns items via API and asserts files on disk.

## Left to the builder

Exact component breakdown, API route naming beyond what's above, chart library (Recharts via shadcn charts),
migration tooling, log retention (default 30 days).
