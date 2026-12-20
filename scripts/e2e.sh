#!/usr/bin/env bash
# End-to-end test: builds the image, starts a throwaway hub, links a fake
# machine (temp HOME, fake codex/opencode binaries) and checks what sync writes.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PROJECT="${E2E_PROJECT:-aihead-e2e}"
PORT="${E2E_PORT:-18765}"
HUB="http://127.0.0.1:$PORT"
WORK="$(mktemp -d)"
LOGIN_PID=""
FAILS=0

export AIHEAD_PORT="$PORT"
export AIHEAD_PUBLIC_URL="$HUB"
unset AIHEAD_SECRET_KEY AIHEAD_DOMAIN AIHEAD_TLS
REAL_HOME="$HOME"
dc() { HOME="$REAL_HOME" docker compose -p "$PROJECT" -f "$ROOT/docker-compose.yml" "$@"; }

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

echo "== build and start hub ($PROJECT on :$PORT)"
dc build
dc up -d aihead
for _ in $(seq 1 60); do
  [ "$(dc ps --format '{{.Health}}' aihead 2>/dev/null)" = healthy ] && break
  sleep 1
done
check "hub container healthy" test "$(dc ps --format '{{.Health}}' aihead)" = healthy
check "GET /api/version" curl -fsS "$HUB/api/version"

echo "== owner, skill, MCP"
api POST /api/setup '{"username":"owner","password":"e2e-password-123"}' >/dev/null
SKILL=e2e-skill
MCP=e2e-mcp
SKILL_ID=$(api POST /api/skills "{\"name\":\"$SKILL\",\"description\":\"e2e\",\"files\":{\"SKILL.md\":\"---\\nname: $SKILL\\ndescription: e2e skill\\n---\\nHello\\n\"}}" | jq -r .id)
MCP_ID=$(api POST /api/mcp "{\"name\":\"$MCP\",\"mode\":\"local\",\"transport\":\"stdio\",\"command\":\"echo\",\"args\":[\"hi\"]}" | jq -r .id)
check "skill and MCP created" test -n "$SKILL_ID" -a "$SKILL_ID" != null -a -n "$MCP_ID" -a "$MCP_ID" != null

echo "== install CLI into temp HOME"
export HOME="$WORK/home"
export XDG_CONFIG_HOME="$WORK/home/.config"
export XDG_DATA_HOME="$WORK/home/.local/share"
export XDG_STATE_HOME="$WORK/home/.local/state"
export XDG_CACHE_HOME="$WORK/home/.cache"
unset CODEX_HOME CLAUDE_CONFIG_DIR
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME" "$XDG_CACHE_HOME"
BIN="$WORK/bin"; FAKE="$WORK/fake"
mkdir -p "$BIN" "$FAKE" "$HOME/.codex" "$XDG_CONFIG_HOME/opencode"
for h in codex opencode; do printf '#!/bin/sh\nexit 0\n' >"$FAKE/$h"; chmod +x "$FAKE/$h"; done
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

assign() { # assign <effect>
  local h
  for h in codex opencode; do
    api PUT "/api/devices/$DEVICE_ID/assignments" "{\"harness\":\"$h\",\"itemKind\":\"skill\",\"itemId\":\"$SKILL_ID\",\"effect\":\"$1\"}" >/dev/null
    api PUT "/api/devices/$DEVICE_ID/assignments" "{\"harness\":\"$h\",\"itemKind\":\"mcp\",\"itemId\":\"$MCP_ID\",\"effect\":\"$1\"}" >/dev/null
  done
}

CODEX_CFG="$HOME/.codex/config.toml"
OC_CFG="$XDG_CONFIG_HOME/opencode/opencode.json"
codex_block() { sed -n '/# >>> aihead managed/,/# <<< aihead managed/p' "$CODEX_CFG"; }

echo "== assign and sync"
assign include
aihead sync >"$WORK/sync.out" 2>&1 || { cat "$WORK/sync.out"; fail "aihead sync"; }
check "codex skill file" test -f "$HOME/.codex/skills/$SKILL/SKILL.md"
check "opencode skill file" test -f "$XDG_CONFIG_HOME/opencode/skills/$SKILL/SKILL.md"
check "codex MCP inside marker block" bash -c "$(declare -f codex_block); CODEX_CFG='$CODEX_CFG'; codex_block | grep -q '\[mcp_servers.$MCP\]'"
check "opencode MCP entry" jq -e ".mcp.servers.\"$MCP\"" "$OC_CFG"

echo "== unassign and sync"
assign inherit
aihead sync >"$WORK/sync2.out" 2>&1 || { cat "$WORK/sync2.out"; fail "aihead sync after unassign"; }
check "codex skill removed" test ! -e "$HOME/.codex/skills/$SKILL"
check "opencode skill removed" test ! -e "$XDG_CONFIG_HOME/opencode/skills/$SKILL"
check "codex MCP removed" bash -c "! grep -q 'mcp_servers.$MCP' '$CODEX_CFG'"
check "opencode MCP removed" bash -c "! jq -e '.mcp.servers.\"$MCP\"' '$OC_CFG'"

echo "== logout"
assign include
aihead sync >/dev/null 2>&1 || true
aihead logout >"$WORK/logout.out" 2>&1 || { cat "$WORK/logout.out"; fail "aihead logout"; }
check "codex MCP gone after logout" bash -c "! grep -q 'mcp_servers.$MCP' '$CODEX_CFG' 2>/dev/null"
check "opencode MCP gone after logout" bash -c "! jq -e '.mcp.servers.\"$MCP\"' '$OC_CFG' 2>/dev/null"
check "skills gone after logout" test ! -e "$HOME/.codex/skills/$SKILL" -a ! -e "$XDG_CONFIG_HOME/opencode/skills/$SKILL"

echo
if [ "$FAILS" -eq 0 ]; then echo "E2E PASS"; else echo "E2E FAIL ($FAILS checks)"; exit 1; fi
