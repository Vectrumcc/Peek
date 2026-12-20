# CLIProxyAPI implementer reference (v8.1.32)

Verified 2026-12-20 against tag `v8.1.32` (commit bdfbde6) AND by running the real image
`eceasy/cli-proxy-api:v8.1.32` (all JSON below was captured from it, not invented).
Source paths are relative to the repo root `github.com/router-for-me/CLIProxyAPI`, written as `file:line`.
License MIT. Go module path is `.../CLIProxyAPI/v8` (docs saying v6 are stale).

Decisions this doc assumes: sidecar container, hub proxies `/v1/*` (+`/v1beta/*`) unchanged, hub is
source of truth for client keys, usage is polled from the usage queue, OAuth via auth-url + pasted URL.
**Use the `/v0/management` API with a legacy-layout config.yaml** (reason in section 2).

## 1. Docker

- Image: `eceasy/cli-proxy-api:v8.1.32` (tag exists on Docker Hub, amd64+arm64, pushed 2026-12-19).
  `latest` is also published; pin the version tag. (`.github/workflows/docker-image.yml`)
- Runs as **root** (uid 0, no `USER`). Workdir `/CLIProxyAPI`, binary `./CLIProxyAPI` (CMD, no ENTRYPOINT).
  Exposed port 8317 only. Debian bookworm, **no curl/wget/sh healthcheck tools verified** (`which curl wget` empty),
  and the image defines **no HEALTHCHECK**. Health is checked by the hub over HTTP.
- Health route: `GET|HEAD /healthz` -> `200 {"status":"ok"}`, no auth (`internal/api/server_routes.go:47-56`).
- Paths in container (from `docker-compose.yml`, confirmed working):
  - config: `/CLIProxyAPI/config.yaml` (default is `./config.yaml` in the workdir, `cmd/server/main.go:594`; override with `-config <path>` CMD).
  - auth dir: whatever `auth-dir` says; compose maps `/root/.cli-proxy-api`. Holds `<name>.json` credential files, `kv.db` (bbolt) and stray `*.lock` files.
  - logs: `/CLIProxyAPI/logs` (only used if `logging-to-file: true` or `request-log: true`).
- **No default config is created.** Missing file is fatal: `failed to load config: stat /CLIProxyAPI/config.yaml: no such file or directory`
  and exit (`internal/config/config_load.go:99` only tolerates it when `DEPLOY=cloud`, which just stands by and never starts the API).
  The hub must write config.yaml before starting the container.
- Startup **rewrites config.yaml in place** (needs a writable bind mount; a single-file bind mount worked):
  appends `server: {server-id: <uuid>}` and bcrypt-hashes a plaintext `remote-management.secret-key` (`internal/config/config_load.go:141,161-170`).
  Read-only mounts work for startup (a plaintext secret then stays plaintext and works) but **every management write fails**:
  `500 {"error":"failed to save config: open /CLIProxyAPI/config.yaml: read-only file system"}`.
  After first start the hub's plaintext secret still authenticates (bcrypt compare), so the hub keeps its own plaintext copy and the file holds only the hash.
- Env vars: the only relevant one is **`MANAGEMENT_PASSWORD`** (`internal/api/handlers/management/handler.go:77-87`). When set it
  (a) enables the management routes even with no secret-key in the file, (b) is accepted as the management key (constant-time compare, never hashed or written),
  and (c) forces `allow-remote` behaviour on (`allowRemoteOverride`). Tested: works with a file that has no `remote-management` block.
  **Recommendation: pass `MANAGEMENT_PASSWORD` via compose env and leave `secret-key` out of the file.**
  There are no env vars for port, auth-dir or client keys (also `TZ`, `DEPLOY`, `GITHUB_TOKEN`, `.env` in workdir exist; irrelevant).
  Set `TZ=UTC`: image default is `Asia/Shanghai` and usage timestamps carry that offset (`2026-12-20T18:43:28.56+08:00`).
- `allow-remote` IS needed when the hub calls from another container: the client IP is the docker bridge IP, not 127.0.0.1/::1
  (`handler.go:358-359,444-446`); otherwise `403 {"error":"remote management disabled"}` (verified). No IP allowlist exists other than
  the localhost-vs-remote switch and the failed-auth ban (section 3). `MANAGEMENT_PASSWORD` also bypasses this check.
  Do not publish 8317 to the LAN unless intended: the hub is the only intended caller of management, so bind it internal-only in compose.

Minimal config.yaml the hub writes on first start (legacy layout, verified to boot and serve):

```yaml
host: ""
port: 8317
auth-dir: "/root/.cli-proxy-api"
remote-management:
  allow-remote: true
  secret-key: "<hub-generated plaintext>"   # omit this line if using MANAGEMENT_PASSWORD
  disable-control-panel: true
usage-statistics-enabled: true               # REQUIRED for the usage queue (default is false!)
redis-usage-queue-retention-seconds: 3600    # default 60, max 3600
logging-to-file: false
request-log: false
debug: false
api-keys:
  - "<hub-internal-key>"                     # NEVER leave empty, see section 4
routing:
  strategy: "round-robin"                    # also: fill-first, weighted-round-robin
```

`usage-statistics-enabled` default false: `internal/config/parse.go:70`; queue gating: `internal/redisqueue/plugin.go:31`
(records dropped unless enabled AND management secret/env exists, `internal/api/server.go:286-288`); retention `parse.go:71`,
`internal/redisqueue/queue.go:10-11,55-63` (<=0 -> 60, >3600 -> 3600).
Ports 1455/54545/51121 in upstream's compose are only needed for the `is_webui` forwarder (section 2.3); not needed for paste flow.

## 2. Management endpoints the hub calls

### Which API generation
Use **`/v0/management`**. Reasons: flat, stable, documented as "remains supported" (`docs/management-api-v8.md`), JSON bodies are plain
lists/objects, and v0 setters keep a legacy-layout config.yaml in its original layout. A successful **v8 write migrates the whole file to the
nested v8 layout** (and in v8 the root `api-keys` means provider groups while client keys move to `access.api-keys`; the two cannot share a key),
which would break hub-written config and v0 paths. v8 reads are harmless; v8 `/credentials` is used below only because it adds expiry/renewal fields.
Base URL from the hub: `http://cliproxy:8317/v0/management`. Auth header on every call: `Authorization: Bearer <secret>` (or `X-Management-Key: <secret>`).
All mutating endpoints respond `200 {"status":"ok"}` after persisting config.yaml; config is hot-reloaded asynchronously (section 4).

### 2.1 Client api-keys (full replace) `config_lists.go:51,159`
- `GET /api-keys` -> `{"api-keys":["sk-a","sk-b"]}` (plaintext, `"api-keys":null` when none).
- `PUT /api-keys` body `["sk-a","sk-b"]` -> `{"status":"ok"}`. Also accepts `{"items":[...]}` but **`{"items":[]}` is rejected (400 `{"error":"invalid body"}`)**; use bare `[]` to clear.
- `PATCH /api-keys` `{"old":"x","new":"y"}` | `{"index":0,"value":"y"}`; `DELETE /api-keys?value=sk-a` or `?index=0`. Prefer full PUT.
- Client auth accepted on `/v1`, `/v1beta`: `Authorization: Bearer`, `X-Api-Key`, `X-Goog-Api-Key`, `?key=`, `?auth_token=` (`docs/sdk-access.md`; Bearer, x-api-key and `?key=` verified).

### 2.2 Provider API keys (all full-list PUT `[...]` or `{"items":[...]}`; GET returns plaintext keys + `auth-index`)
- Claude: `GET|PUT|PATCH|DELETE /claude-api-key` (`config_lists.go:607-860`)
  ```json
  PUT [{"api-key":"sk-ant-...","base-url":"","prefix":"","models":[{"name":"claude-sonnet-5-5","alias":"sonnet-api"}]}]
  GET {"claude-api-key":[{"api-key":"sk-ant-api-xxx","base-url":"","proxy-url":"","models":[{"name":"claude-sonnet-5-5","alias":"sonnet-api"}],"auth-index":"6ef35a81eb9a6372"}]}
  ```
  Extra fields: `priority`, `weight`, `proxy-url`, `headers{}`, `excluded-models[]`. PATCH: `{"match":"<api-key>"|"index":0,"value":{...partial...}}` (404 `{"error":"item not found"}`).
  DELETE: `?api-key=<key>[&base-url=<url>]` (400 if several share the key and no base-url) or `?index=N`.
- Codex: `/codex-api-key`, same shape; `base-url` required semantics: `{"api-key":"sk-..","base-url":"https://api.openai.com/v1","models":[{"name":"gpt-5","alias":"g5"}]}`.
- Gemini: `/gemini-api-key`: `{"gemini-api-key":[{"api-key":"AIza..","models":[{"name":"gemini-2.5-pro","alias":"gp"}],"auth-index":"..."}]}` (`base-url`, `prefix`, `proxy-url` optional).
- OpenAI-compatible: `/openai-compatibility` (`config_lists.go:866-1032`). Entries without `base-url` are silently dropped on PUT.
  ```json
  PUT [{"name":"mock","base-url":"http://host/v1","api-key-entries":[{"api-key":"upstream-secret"}],"models":[{"name":"mock-model","alias":"gpt-mock"}]}]
  GET {"openai-compatibility":[{"name":"mock","disabled":false,"base-url":"http://host/v1","api-key-entries":[{"api-key":"upstream-secret","auth-index":"b63558b7984b03a1"}],"models":[{"name":"mock-model","alias":"gpt-mock"}]}]}
  ```
  PATCH `{"name":"mock","value":{"disabled":true}}` (also `prefix`,`priority`,`headers`,`models`,`api-key-entries`); DELETE `?name=mock` or `?index=N`.
- Model `alias` = client-visible id; `name` = upstream id; `force-mapping:true` also forces it. `GET /v1/models` showed the alias (`gpt-mock`), not the upstream name.
- Invalid JSON -> `400 {"error":"invalid body"}`.

### 2.3 OAuth login for subscriptions (all `GET`, return `200`)
Endpoints (`server_management.go:191-198`): `/anthropic-auth-url`, `/codex-auth-url`, `/antigravity-auth-url`, `/kimi-auth-url`, `/kimi-ai-auth-url`,
`/xai-auth-url`, `/devin-auth-url`, `/meta-auth-url` (plus Copilot/Google Ultra via v8). Equivalent v8: `GET|POST /v8/management/oauth/auth-url?provider=claude|codex|antigravity|...`.
**Gemini CLI, Qwen and iFlow logins no longer exist** (Google subscription = `antigravity` or `google-ultra`; plain Gemini = `gemini-api-key`).
Unknown provider via v8 -> bare `404`.

Response (verified, same shape for all):
```json
{"status":"ok","state":"29Ww9HmGr9ABMazzMIPfsbIuJBOLXNMA9mG_F6EmxHU","url":"https://claude.ai/oauth/authorize?client_id=9d1c250a-...&code=true&code_challenge=...&redirect_uri=http%3A%2F%2Flocalhost%3A54545%2Fcallback&response_type=code&scope=...&state=29Ww..."}
```
Redirect URIs are hard-coded loopback: Claude `http://localhost:54545/callback` (`internal/auth/claude/anthropic_auth.go:35`),
Codex `http://localhost:1455/auth/callback`, Antigravity `http://localhost:51121/oauth-callback`. The user's browser lands on ITS OWN localhost and shows a connection error;
that is expected. UI instruction: "copy the full URL from the address bar and paste it".
- Query params: `is_webui=true` (**omit it**): makes the server bind `0.0.0.0:54545` (or 1455) and 302-redirect the browser's callback to the server's own `/anthropic/callback` (`auth_files_provider_oauth.go:149-163`,
  `auth_files_oauth_callback.go:55-110`). Only useful if the browser machine reaches the container's port as "localhost". Without it nothing is bound; the session waits up to 5 min for the callback to be POSTed.
  Targeted re-login: `name=<credential file>` / `auth_index` (v8). `proxy_url` only in v8 body.
- Submit pasted URL: `POST /oauth-callback` (v8: `/oauth/callback`), `Content-Type: application/json`, no body size issues:
  ```json
  {"provider":"anthropic","redirect_url":"http://localhost:54545/callback?code=...#...&state=<state>"}
  ```
  Also accepts discrete `code`, `state`, `error`. `provider` is optional (inferred from state); `anthropic` and `claude` are both accepted, `codex`/`openai`, `antigravity`.
  Claude's `code` may contain `#state` suffix; the server splits on `#`. Responses (`oauth_callback.go:46-137`):
  `200 {"status":"ok"}` (accepted only, exchange runs async), `400 {"status":"error","error":"state is required"|"invalid state"|"code or error is required"|"invalid redirect_url"|"provider does not match state"}`,
  `404 {"status":"error","error":"unknown or expired state"}`, `409 {"status":"error","error":"oauth flow is already completed"|<previous error text>}`.
- Poll: `GET /get-auth-status?state=<state>` (v8: `/oauth/status`) (`auth_files_provider_oauth.go:1440`). Always HTTP 200 with
  `{"status":"wait"}` (pending) | `{"status":"ok"}` (saved; also returned when `state` missing) | `{"status":"error","error":"Failed to exchange authorization code for tokens"}` |
  `{"status":"error","error":"unknown or expired state"}`. Bad state syntax -> `400 {"status":"error","error":"invalid state"}`. Session TTL 30 min (`oauth_sessions.go:21`), callback wait 5 min.
- Cancel: `DELETE /oauth-session?state=<state>` -> `{"status":"ok","cancelled":true}` (v8: `/oauth/session`).
- On success the credential is written to `<auth-dir>/<provider>-<email>[-...].json` and picked up by the watcher; poll `/auth-files` to see it.
- `/anthropic/callback`, `/codex/callback` on port 8317 are unauthenticated public routes (state-validated). **Do not proxy them from the hub.**

### 2.4 Credentials (auth files)
- `GET /auth-files` (`server_management.go:180`). Real response (trimmed; each entry also has `recent_requests` = 20 buckets `{"time":"18:40-18:50","success":0,"failed":0}`, `cooldowns:[]`, `quota:{"signals":{}}`):
  ```json
  {"files":[{"id":"claude-me@example.com.json","name":"claude-me@example.com.json","auth_index":"a06e37974172d5fb",
    "provider":"claude","type":"claude","email":"me@example.com","account":"me@example.com","label":"me@example.com","account_type":"oauth",
    "status":"active","status_message":"","disabled":false,"unavailable":false,"runtime_only":false,"source":"file",
    "success":0,"failed":0,"last_refresh":"2026-12-20T00:00:00Z","created_at":"...","updated_at":"...","modtime":"...","size":181,
    "path":"/root/.cli-proxy-api/claude-me@example.com.json"}],"observed_at":"2026-12-20T10:44:07.765230774Z"}
  ```
  `status` values seen: `active`, `disabled`. `path` leaks container paths; strip before sending to the UI. Optional extras when known: `next_retry_after`, `project_id`, `tos_appeal_url`, `quota`, `model_quotas`.
- **Expiry / sign-in state is NOT in v0**. Use `GET /v8/management/credentials` (same list, `server_management_v8.go:58`) which adds:
  `access_token_expires_at`, `adopted`, `adopted_at`, `inference_verified`, `quota_blocked`, `recovery_stage` (e.g. `loaded`), `renewal_state` (e.g. `awaiting_first_renewal`),
  `renewal_verified`, `requires_sign_in` (bool; true when refresh token was rejected -> show "re-login"), `refresh_error`, `next_action`, `next_refresh_after`.
- Enable/disable: `PATCH /auth-files/status` `{"name":"<file>","disabled":true}` -> `{"disabled":true,"status":"ok"}`.
- Delete: `DELETE /auth-files?name=<file>` -> `{"status":"ok"}`; unknown -> `404 {"error":"auth file not found"}`; `?all=true` deletes everything (careful).
- Refresh: `POST /auth-files/refresh` `{"name":"<file>"}` | `{"auth_index":"..."}` | `{"all":true}`. Failure example (500): `{"error":"token refresh failed with status 401: {...\"code\":\"token_expired\"}"}`. Auto-refresh also runs every 15 min.
- Upload (hub can import a file): `POST /auth-files?name=x.json` with raw JSON body (Content-Type json) or multipart `file`; minimal `{"type":"claude","email":..,"access_token":..,"refresh_token":..,"expired":"RFC3339"}` was accepted (`auth_files_crud.go:57-143`).
- Per-credential models: `GET /auth-files/models?name=<file>` -> `{"models":[{"id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5","owned_by":"anthropic","type":"claude"}, ...]}`.
- Quota: `GET /quota/providers` (`{"providers":[]}` here, plugin-provided), `POST /quota/fetch`, `/plugins/:id/quota`. No built-in subscription-quota numbers were observed; treat as optional.

### 2.5 Model aliases for OAuth credentials
`GET|PUT|PATCH|DELETE /oauth-model-alias` (`config_lists.go:1315`). Keyed by channel (`claude`, `codex`, `antigravity`, `kimi`, `xai`, `devin`, `meta`, `copilot`, `vertex`, `aistudio`).
PUT replaces everything; GET returns `{"oauth-model-alias":null}` when empty.
```json
PUT {"claude":[{"name":"claude-sonnet-5-5","alias":"sonnet","fork":true}]}
GET {"oauth-model-alias":{"claude":[{"name":"claude-sonnet-5-5","alias":"sonnet","fork":true}]}}
```
`fork:true` = alias is listed in addition to the original id; without it the alias replaces it (`config_types.go:905-920`). Optional `display-name`, `force-mapping`.
These do not apply to provider API-key groups; those use per-key `models[].alias` (2.2).

### 2.6 Usage queue (poll) `internal/api/handlers/management/usage.go:24`
`GET /usage-queue?count=N` (default 1, no upper bound; `count<=0` -> 400). **Destructive FIFO pop** of the oldest N records; returns `[]` when empty. In-memory only,
items older than the retention window (60 s default, 3600 max) are dropped silently, queue is wiped on restart or when disabled. Single consumer only: poll every 2-5 s with `count=500`, insert into SQLite
keyed by `execution_id` (unique per upstream execution; `request_id`/`trace_id` are per inbound request and repeat on retries/fallbacks). There is no ack: if your insert fails after the pop, those records are gone, so insert in a transaction right after each poll and keep an in-process retry buffer.
Real record (OpenAI-compatible upstream, non-stream; the stream record is identical with `"stream":true`):
```json
{"timestamp":"2026-12-20T18:43:28.564232566+08:00","latency_ms":0,"ttft_ms":0,"source":"upstream-secret","auth_index":"b63558b7984b03a1",
 "client_ip":"172.17.0.1","resolved_client_ip":"172.17.0.1","x_forwarded_for":"","user_agent":"curl/8.24.0",
 "tokens":{"input_tokens":11,"output_tokens":3,"reasoning_tokens":0,"cached_tokens":0,"cache_read_tokens":0,"cache_read_tokens_present":true,"cache_creation_tokens":0,"total_tokens":14},
 "failed":false,"generate":true,"stream":false,"fail":{"status_code":200,"body":""},
 "accounting_version":2,"token_breakdown":{"schema_version":2,"quality":"complete","total_tokens":14,
   "input":{"total_tokens":11,"uncached_tokens":11,"cache_read_tokens":0,"cache_write_tokens":0},
   "output":{"total_tokens":3,"non_reasoning_tokens":3,"reasoning_tokens":0},"unclassified_tokens":0},
 "provider":"openai-compatible-mock","base_url":"http://172.17.0.1:19999/v1","auth_id":"openai-compatibility:mock:c0b8e71d5ffd",
 "executor_type":"OpenAICompatExecutor","model":"mock-model","alias":"gpt-mock","endpoint":"POST /v1/chat/completions","auth_type":"apikey",
 "api_key":"sk-dev-one","is_native_key":true,"access_provider":"config-inline",
 "request_id":"01a2930c-a2b3-...","execution_id":"665c670f-449c-...","trace_id":"01a2930c-a2b3-...","session_id":"1cadd750-...","reasoning_effort":"","service_tier":"auto","response_model":"mock-model"}
```
Field semantics (`internal/redisqueue/plugin.go:86-170`):
- **`api_key` is the FULL plaintext client key** (`server_middleware.go:525` -> `coreusage.WithAPIKey`). Map it to the device in SQLite; do not log or forward it.
- `model` = upstream model, `alias` = what the client asked for (equal when no alias). Price on `model` (or `response_model`).
- `provider` (e.g. `claude`, `codex`, `openai-compatible-<name>`), `auth_type` (`apikey`/`oauth`), `auth_index` joins to `/auth-files` `auth_index`; `auth_id` is the file name for OAuth credentials.
- Anthropic extras: `tokens.cache_creation_tokens` plus optional `cache_creation_5m_tokens`/`_1h_tokens`; `cache_read_tokens`; for Claude `input_tokens` semantics follow `token_breakdown` (use `token_breakdown.input.uncached_tokens`/`cache_read_tokens`/`cache_write_tokens` for pricing, not `input_tokens` blindly).
- Failures: `failed:true`, `fail:{"status_code":429,"body":"..."}` (`fail.state_only:true` records are credential-health updates, skip for counting).
- **`source` contains the upstream credential identifier: for API-key providers it is the raw upstream key** (seen: `"source":"upstream-secret"`); for OAuth it is the email. Never persist or display it raw; use `auth_index`.
- `cost_details` is `omitempty` and was absent in my sample; compute cost yourself from tokens.
- `timestamp` is RFC3339 with server TZ offset (set `TZ=UTC`).
Related: `GET /usage-statistics-enabled` -> `{"usage-statistics-enabled":true}`; `PUT` same path toggles. v8 alias: `/v8/management/observability/usage/queue`.
`GET /api-key-usage` only gives per-provider-key success/failed buckets (not client keys); not useful.

### 2.7 `/v1/models` (client-facing, needs a client key)
`GET /v1/models` -> `{"object":"list","data":[{"id":"gpt-mock","object":"model","created":1797763407,"owned_by":"mock"}]}` (OpenAI shape; with `x-api-key` + `anthropic-version` it is the Claude shape, Gemini shape on `/v1beta/models`).
The list is the union of all enabled credentials' models after aliasing; **it is empty (`{"data":[],"object":"list"}`) when no credential is configured**. Disabled credentials drop their models.
Routes (`internal/api/server_routes.go:69-98,152-158`): `/v1/chat/completions`, `/v1/completions`, `/v1/messages`, `/v1/messages/count_tokens`, `/v1/responses` (POST + WebSocket GET), `/v1/responses/compact`, `/v1/models`, `/v1/images/*`, `/v1beta/models/*action`, `/v1beta/models`.
Unknown model: `400 {"error":{"message":"unknown provider for model nope","type":"invalid_request_error","code":"model_not_found","param":"model"}}`
(`/v1/messages` flavor: `{"type":"error","error":{"type":"invalid_request_error","message":"unknown provider for model claude-x"}}`).

## 3. Errors and status codes (management)

Auth logic: `handler.go:351-510`.
| Case | Status / body |
|---|---|
| No secret-key and no `MANAGEMENT_PASSWORD` | every `/v0/management/*` and `/v8/management/*` is **404** (routes not registered; `server.go:286-292`) |
| Header missing | `401 {"error":"missing management key"}` |
| Wrong key | `401 {"error":"invalid management key"}` |
| Non-localhost caller, `allow-remote:false`, no env password | `403 {"error":"remote management disabled"}` |
| Banned IP | `403 {"error":"IP banned due to too many failed attempts. Try again in 30m0s"}` |
| Bad body | `400 {"error":"invalid body"}` (also `missing fields`, `missing index or value`) |
| Not found | `404 {"error":"item not found"}` / `{"error":"auth file not found"}` |
| Config save failed | `500 {"error":"failed to save config: ..."}` |
- **Lockout**: 5 failed attempts (missing or wrong key, counted per client IP) -> that IP is banned 30 minutes with 403, and the ban applies even to the correct key (verified: 5x401 then 403 on the valid key). State is in memory only (`restart` clears it; idle entries purged after 2 h). The hub is a single IP, so one bug (wrong secret after rotation) locks the hub out of management for 30 min. Hub should fail fast on the first 401/403, never retry-loop, and validate the secret once at startup.
- `OPTIONS` preflight returns 204 without auth. Every management response carries `X-CPA-VERSION`, `X-CPA-SERVER-ID`.
- No rate limiting on `/v1` itself; client auth failures: `401 {"error":"Missing API key"}` / `{"error":"Invalid API key"}`.

## 4. Gotchas

1. **Empty `api-keys` = `/v1` is completely open** (no auth). Verified: with `api-keys: []` `GET /v1/models` returned 200 with no header (`internal/api/server_middleware.go:508-515`, `sdk/access/manager.go:50-52`: no providers -> auth disabled).
   The hub must always keep at least one non-empty key in the list (e.g. a hub-internal key it also uses for health/model probes) and never PUT an empty list, and CPA's 8317 must not be published to the LAN.
2. Template keys `your-api-key-1/2/3` in `api-keys` put the server in "safe mode": all proxy endpoints return 403 `unsafe_example_api_key` (`internal/safemode/example_api_keys.go`). Do not use those strings.
3. Config reload latency is tiny: after `PUT /api-keys` returned, a new key was accepted within ~18 ms and the removed key rejected within ~14 ms (measured polling). The reload is async after the HTTP response, so poll briefly (<=1 s) if you need a guarantee. Writes are serialized by a mutex; avoid concurrent PUTs (last write wins, each is a full replace).
4. Hub is source of truth: reconcile on startup by `PUT /api-keys` with the full list (+ the internal key). Hand edits of config.yaml by anyone else are hot-reloaded and would be overwritten by the next PUT.
5. Config writes are comment-preserving and rewrite the file. Never edit config.yaml from the hub while the container runs except via the API; if the hub must create it, do so before `docker compose up`.
6. v0 reads return secrets in plaintext (client keys, provider keys, `usage-queue` `api_key`). Keep the management secret and this traffic on the internal compose network.
7. Reverse proxying `/v1/*` (`server_routes.go:69`, `Connection: keep-alive` on SSE):
   - SSE responses: `Content-Type: text/event-stream`, `Cache-Control: no-cache`, chunked. Use `httputil.ReverseProxy` with `FlushInterval: -1` (it flushes `text/event-stream` automatically); do not buffer or set write timeouts shorter than the longest generation.
   - **CPA gzip/zstd-compresses responses, including SSE, whenever the client sends `Accept-Encoding`** (verified `Content-Encoding: gzip` on a stream; `server.response-compression`). Pass `Accept-Encoding` and `Content-Encoding` through untouched, or drop the request header to get identity.
   - CPA replies with `Access-Control-Allow-Origin: *` and its own CORS headers on every response; strip or override them in the hub to avoid duplicate/conflicting values.
   - Response header `X-CPA-Trace-Id` is useful for log correlation (also equals `trace_id` in usage records).
   - Forward `Authorization`/`x-api-key`/`x-goog-api-key`, `anthropic-version`, `anthropic-beta` and the request body unchanged. `/v1/responses` also supports WebSocket upgrade (`GET`); the proxy must handle `Upgrade`/`Connection` (ReverseProxy does on Go 1.12+).
   - Preserve the client key end-to-end (hub does not re-sign). The hub's own device-key check can happen in the hub, but usage attribution relies on the key reaching CPA, so every device key must be in CPA's list.
   - Set `X-Forwarded-For` normally; CPA ignores it unless `trusted-proxies` lists the hub's IP (otherwise usage `client_ip` is the hub container IP). Add `trusted-proxies: ["<hub cidr>"]` if you want the real device IP (restart required).
8. Do not expose `/v0/management`, `/v8/management`, `/management.html`, `/anthropic/callback`, `/codex/callback`, `/keep-alive`, `/v1/tunnel`, `/backend-api/codex` through the hub. Proxy only `/v1/*` and `/v1beta/*`.
9. The control panel is a GitHub-downloaded asset; `disable-control-panel: true` removes the route and download (`/management.html` then 404).
10. Config key `usage-statistics-enabled` can also be toggled via the API, but the queue only exists when a management secret/env password is set; after a restart it follows the file.
11. Startup spawns background network calls (Antigravity/Grok version refresh, model catalog downloads every 3 h from the official catalog URL). The container needs outbound internet; failed refreshes are non-fatal.
12. Credentials with refresh problems surface only via v8 `/credentials` (`requires_sign_in`) and via `status`/`status_message` in v0 listing; there is no push event.
13. OAuth sessions and the 1455/54545 forwarders live in container memory: a CPA restart invalidates all pending `state` values (status becomes `unknown or expired state`).
14. v8 writes (not used here) require `If-Match` only when you send it; unconditional write is allowed (`docs/management-api-v8.md`, ETag section). Not exercised.

Not verified live: a successful real OAuth exchange (needs a real account), successful `auth-files/refresh`, subscription quota payloads, `cost_details` population, v8 write behaviour.
