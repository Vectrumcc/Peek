#!/usr/bin/env bash
# End-to-end test: builds the image, starts a throwaway hub, links a fake
# machine (temp HOME, fake codex/opencode binaries) and checks what sync writes.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PROJECT="${E2E_PROJECT:-aihead-e2e}"
PORT="${E2E_PORT:-18765}"
HUB="http://127.0.0.1:$PORT"
WORK="$(mktemp -d)"
mkdir -p "$WORK/compose"
LOGIN_PID=""
FAILS=0

# docker-compose.yml's `env_file: .env` would leak the repo's .env into the
# container, so run from a copy of the compose file in WORK (no .env there).
export AIHEAD_PORT="$PORT"
export AIHEAD_PUBLIC_URL="$HUB"
unset AIHEAD_SECRET_KEY AIHEAD_DOMAIN AIHEAD_TLS
REAL_HOME="$HOME"
dc() { HOME="$REAL_HOME" docker compose -p "$PROJECT" --env-file /dev/null --project-directory "$WORK/compose" -f "$WORK/compose/docker-compose.yml" "$@"; }

cleanup() {
  [ -n "$LOGIN_PID" ] && kill "$LOGIN_PID" 2>/dev/null || true
  dc down -v >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

pass() { echo "PASS: $1"; }
fail() { echo "FAIL: $1"; FAILS=$((FAILS + 1)); }
check() { # check <description> <command...>
  local d="$1"; shift
  if "$@" >/dev/null 2>&1; then pass "$d"; else fail "$d"; fi
}

JAR="$WORK/cookies"
api() { # api METHOD PATH [JSON]
  local m="$1" p="$2"; shift 2
  curl -fsS -X "$m" -b "$JAR" -c "$JAR" -H 'X-Requested-With: aihead' \
    -H 'Content-Type: application/json' ${1:+--data "$1"} "$HUB$p"
}

# compose copy with an absolute build context
sed "s|context: \.\$|context: $ROOT|" "$ROOT/docker-compose.yml" >"$WORK/compose/docker-compose.yml"
grep -q "context: $ROOT\$" "$WORK/compose/docker-compose.yml" || { echo "FAIL: compose build context not rewritten"; exit 1; }

echo "== build and start hub + CLIProxyAPI sidecar ($PROJECT on :$PORT)"
dc build
dc up -d
for _ in $(seq 1 60); do
  [ "$(dc ps --format '{{.Health}}' aihead 2>/dev/null)" = healthy ] && break
  sleep 1
done
check "hub container healthy" test "$(dc ps --format '{{.Health}}' aihead)" = healthy
check "GET /api/version" curl -fsS "$HUB/api/version"

echo "== owner, skill, MCP"
SETUP_CODE=$(dc logs aihead 2>&1 | grep -o 'first-run setup code: [A-Z]*-[A-Z]*' | tail -1 | awk '{print $NF}')
check "setup code in hub log" test -n "$SETUP_CODE"
api POST /api/setup "{\"username\":\"owner\",\"password\":\"e2e-password-123\",\"setupCode\":\"$SETUP_CODE\"}" >/dev/null
SKILL=e2e-skill        # assigned to claude-code, codex and opencode
SKILL_OC=e2e-oc-only   # assigned to opencode only
MCP=e2e-mcp
mkskill() { api POST /api/skills "{\"name\":\"$1\",\"description\":\"e2e\",\"files\":{\"SKILL.md\":\"---\\nname: $1\\ndescription: e2e skill\\n---\\nHello\\n\"}}" | jq -r .id; }
SKILL_ID=$(mkskill "$SKILL")
SKILL_OC_ID=$(mkskill "$SKILL_OC")
MCP_ID=$(api POST /api/mcp "{\"name\":\"$MCP\",\"mode\":\"local\",\"transport\":\"stdio\",\"command\":\"echo\",\"args\":[\"hi\"]}" | jq -r .id)
check "skills and MCP created" test -n "$SKILL_ID" -a "$SKILL_ID" != null -a -n "$SKILL_OC_ID" -a "$SKILL_OC_ID" != null -a -n "$MCP_ID" -a "$MCP_ID" != null

echo "== AI proxy through the CLIProxyAPI sidecar"
ai_healthy() { api GET /api/ai/status | jq -e '.healthy == true'; }
AI_OK=0
for _ in $(seq 1 60); do ai_healthy >/dev/null 2>&1 && { AI_OK=1; break; }; sleep 1; done
check "sidecar healthy (/api/ai/status)" test "$AI_OK" = 1
# `compose port` exits 0 with ":0" for an unpublished port, so judge by output.
sidecar_unpublished() { local p; p=$(dc port cliproxy 8317 2>/dev/null) || return 0; [ -z "$p" ] || [ "$p" = ":0" ]; }
check "sidecar port 8317 not published" sidecar_unpublished
v1code() { curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $1" "$HUB/v1/models"; }
AI_KEY_JSON=$(api POST /api/ai/keys '{"name":"e2e-ai-key"}')
AI_KEY=$(echo "$AI_KEY_JSON" | jq -r .key)
AI_KEY_ID=$(echo "$AI_KEY_JSON" | jq -r .id)
check "manual AI key created" test -n "$AI_KEY" -a "$AI_KEY" != null
CODE=000
for _ in $(seq 1 15); do CODE=$(v1code "$AI_KEY"); [ "$CODE" = 200 ] && break; sleep 1; done
check "GET /v1/models with valid key -> 200 (got $CODE)" test "$CODE" = 200
check "GET /v1/models with bogus key -> 401" test "$(v1code aih_key_bogus)" = 401
api DELETE "/api/ai/keys/$AI_KEY_ID" >/dev/null
CODE=000
for _ in $(seq 1 5); do CODE=$(v1code "$AI_KEY"); [ "$CODE" = 401 ] && break; sleep 1; done
check "deleted key -> 401 within 5s (got $CODE)" test "$CODE" = 401

echo "== install CLI into temp HOME"
export HOME="$WORK/home"
export XDG_CONFIG_HOME="$WORK/home/.config"
export XDG_DATA_HOME="$WORK/home/.local/share"
export XDG_STATE_HOME="$WORK/home/.local/state"
export XDG_CACHE_HOME="$WORK/home/.cache"
unset CODEX_HOME CLAUDE_CONFIG_DIR
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME" "$XDG_CACHE_HOME"
BIN="$WORK/bin"; FAKE="$WORK/fake"
mkdir -p "$BIN" "$FAKE" "$HOME/.claude" "$HOME/.codex" "$XDG_CONFIG_HOME/opencode"
for h in codex opencode; do printf '#!/bin/sh\nexit 0\n' >"$FAKE/$h"; chmod +x "$FAKE/$h"; done
# Fake `claude`: emulates `mcp add-json --scope user <name> -` (JSON on stdin)
# and `mcp remove --scope user <name>` against $HOME/.claude.json; logs argv.
cat >"$FAKE/claude" <<'PY'
#!/usr/bin/env python3
import json, os, sys
home = os.environ["HOME"]
with open(os.path.join(home, "claude-calls.log"), "a") as f:
    f.write(" ".join(sys.argv[1:]) + "\n")
path = os.path.join(home, ".claude.json")
doc = json.load(open(path)) if os.path.exists(path) else {}
servers = doc.setdefault("mcpServers", {})
a = sys.argv[1:]
if a[:4] == ["mcp", "add-json", "--scope", "user"] and len(a) == 6:
    if a[4] in servers:
        sys.exit(1)
    servers[a[4]] = json.loads(sys.stdin.read() if a[5] == "-" else a[5])
elif a[:4] == ["mcp", "remove", "--scope", "user"] and len(a) == 5:
    if a[4] not in servers:
        sys.exit(1)
    del servers[a[4]]
else:
    sys.exit(2)
json.dump(doc, open(path, "w"))
PY
chmod +x "$FAKE/claude"
export PATH="$BIN:$FAKE:/usr/local/bin:/usr/bin:/bin"
curl -fsSL "$HUB/install.sh" | AIHEAD_INSTALL_DIR="$BIN" sh
check "aihead installed" test -x "$BIN/aihead"
HUB_VER=$(curl -fsS "$HUB/api/version" | jq -r .version)
check "aihead version ($HUB_VER) matches hub" bash -c "'$BIN/aihead' version | grep -q '$HUB_VER'"

echo "== login and approve"
aihead login --server "$HUB" --no-daemon >"$WORK/login.out" 2>&1 &
LOGIN_PID=$!
CODE=""
for _ in $(seq 1 30); do
  CODE=$(sed -n 's/.*confirm code \([A-Za-z0-9-]*\).*/\1/p' "$WORK/login.out" | head -1)
  [ -n "$CODE" ] && break
  sleep 1
done
[ -n "$CODE" ] || { cat "$WORK/login.out"; fail "user code printed"; exit 1; }
pass "user code printed ($CODE)"
check "pending device visible" api GET "/api/device/pending/$CODE"
api POST /api/device/approve "{\"userCode\":\"$CODE\",\"name\":\"e2e-box\",\"profileId\":\"\"}" >/dev/null
wait "$LOGIN_PID" && LOGIN_RC=0 || LOGIN_RC=$?
LOGIN_PID=""
check "login completed" test "$LOGIN_RC" = 0
DEVICE_ID=$(api GET /api/devices | jq -r '.[0].id // .devices[0].id')
check "device registered" test -n "$DEVICE_ID" -a "$DEVICE_ID" != null

put() { # put <harness> <kind> <id> <effect>
  api PUT "/api/devices/$DEVICE_ID/assignments" "{\"harness\":\"$1\",\"itemKind\":\"$2\",\"itemId\":\"$3\",\"effect\":\"$4\"}" >/dev/null
}
assign() { # assign <include|inherit>
  local h
  for h in claude-code codex opencode; do
    put "$h" skill "$SKILL_ID" "$1"
    put "$h" mcp "$MCP_ID" "$1"
  done
  put opencode skill "$SKILL_OC_ID" "$1"
}

CLAUDE_JSON="$HOME/.claude.json"
CLAUDE_LOG="$HOME/claude-calls.log"
CODEX_CFG="$HOME/.codex/config.toml"
OC_CFG="$XDG_CONFIG_HOME/opencode/opencode.json"
codex_block() { sed -n '/# >>> aihead managed/,/# <<< aihead managed/p' "$CODEX_CFG"; }

echo "== assign and sync"
assign include
aihead sync >"$WORK/sync.out" 2>&1 || { cat "$WORK/sync.out"; fail "aihead sync"; }
check "claude-code skill file" test -f "$HOME/.claude/skills/$SKILL/SKILL.md"
check "claude mcp add-json called" grep -q "^mcp add-json --scope user $MCP -$" "$CLAUDE_LOG"
check "claude.json has MCP entry" jq -e ".mcpServers.\"$MCP\"" "$CLAUDE_JSON"
check "codex skill file" test -f "$HOME/.codex/skills/$SKILL/SKILL.md"
check "opencode-only skill file" test -f "$XDG_CONFIG_HOME/opencode/skills/$SKILL_OC/SKILL.md"
check "opencode skips shared skill (provided via ~/.claude/skills)" test ! -e "$XDG_CONFIG_HOME/opencode/skills/$SKILL"
check "codex MCP inside marker block" bash -c "$(declare -f codex_block); CODEX_CFG='$CODEX_CFG'; codex_block | grep -q '\[mcp_servers.$MCP\]'"
check "opencode MCP entry" jq -e ".mcp.servers.\"$MCP\"" "$OC_CFG"

echo "== unassign and sync"
assign inherit
aihead sync >"$WORK/sync2.out" 2>&1 || { cat "$WORK/sync2.out"; fail "aihead sync after unassign"; }
check "claude-code skill removed" test ! -e "$HOME/.claude/skills/$SKILL"
check "claude mcp remove called" grep -q "^mcp remove --scope user $MCP$" "$CLAUDE_LOG"
check "claude.json MCP removed" bash -c "! jq -e '.mcpServers.\"$MCP\"' '$CLAUDE_JSON'"
check "codex skill removed" test ! -e "$HOME/.codex/skills/$SKILL"
check "opencode-only skill removed" test ! -e "$XDG_CONFIG_HOME/opencode/skills/$SKILL_OC"
check "codex MCP removed" bash -c "! grep -q 'mcp_servers.$MCP' '$CODEX_CFG'"
check "opencode MCP removed" bash -c "! jq -e '.mcp.servers.\"$MCP\"' '$OC_CFG'"

echo "== logout"
assign include
aihead sync >/dev/null 2>&1 || { fail "aihead sync before logout"; }
check "claude MCP present before logout" jq -e ".mcpServers.\"$MCP\"" "$CLAUDE_JSON"
aihead logout >"$WORK/logout.out" 2>&1 || { cat "$WORK/logout.out"; fail "aihead logout"; }
check "claude MCP gone after logout" bash -c "! jq -e '.mcpServers.\"$MCP\"' '$CLAUDE_JSON'"
check "codex MCP gone after logout" bash -c "! grep -q 'mcp_servers.$MCP' '$CODEX_CFG' 2>/dev/null"
check "opencode MCP gone after logout" bash -c "! jq -e '.mcp.servers.\"$MCP\"' '$OC_CFG' 2>/dev/null"
check "skills gone after logout" test ! -e "$HOME/.claude/skills/$SKILL" -a ! -e "$HOME/.codex/skills/$SKILL" -a ! -e "$XDG_CONFIG_HOME/opencode/skills/$SKILL_OC"

echo
if [ "$FAILS" -eq 0 ]; then echo "E2E PASS"; else echo "E2E FAIL ($FAILS checks)"; exit 1; fi
