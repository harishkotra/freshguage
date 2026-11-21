#!/usr/bin/env bash
# One-command reproduction of the FreshGauge demo: detect -> enforce -> prevent.
#
#   ./demo/demo.sh
#
# Prereqs: run ./setup.sh once so bin/ paths are rewritten for this checkout.
#
# Everything is offline: mocks.py serves both the OpenAI and Tavily responses, so this
# spends no credits and needs no API keys. The three phases differ only in plugin config,
# which is what you would change in a real deployment too.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PORT="${PORT:-8080}"
ADMIN="http://127.0.0.1:${ADMIN:-8091}" # full base URL of the plugin audit surface

HOST_BIN="$ROOT/bin/bifrost-host"
[ -x "$HOST_BIN" ] || { echo "missing bin/bifrost-host (run ./setup.sh first)"; exit 1; }
[ -f "$ROOT/bin/freshness.so" ] || { echo "missing bin/freshness.so (run ./setup.sh first)"; exit 1; }

# Auth is disabled in the demo config, so the key header is cosmetic here; a real
# deployment swaps in a Bifrost virtual key and leaves the rest untouched.
VK="${VK:-sk-bf-freshgauge-demo}"

HOST_PID=""
MOCK_PID=""
cleanup() {
  [ -n "$HOST_PID" ] && kill "$HOST_PID" 2>/dev/null || true
  [ -n "$MOCK_PID" ] && kill "$MOCK_PID" 2>/dev/null || true
}
trap cleanup EXIT

set_config() { # set_config <key> <json-value> — writes the freshness plugin block
  python3 - "$ROOT/demo/config.json" "$1" "$2" <<'PY'
import json,sys
path,key,val=sys.argv[1],sys.argv[2],sys.argv[3]
cfg=json.load(open(path))
for p in cfg["plugins"]:
    if "freshness" in p.get("name","").lower():
        p["config"][key]=json.loads(val)
json.dump(cfg,open(path,"w"),indent=2)
PY
}

start_host() {
  "$HOST_BIN" -app-dir "$ROOT/demo" -port "$PORT" -log-level info >/tmp/freshgauge-host.log 2>&1 &
  HOST_PID=$!
  for _ in $(seq 1 40); do
    grep -q "plugin status: freshness - active" /tmp/freshgauge-host.log 2>/dev/null && return 0
    sleep 1
  done
  echo "plugin did not load; see /tmp/freshgauge-host.log"; exit 1
}

stop_host() {
  if [ -n "$HOST_PID" ]; then
    kill "$HOST_PID" 2>/dev/null || true
    wait "$HOST_PID" 2>/dev/null || true
  fi
  HOST_PID=""
}

ask() { # ask <outfile> — one completion through the gateway, printing wall time
  local t0
  t0=$(python3 -c 'import time;print(time.time())')
  curl -sS -X POST "http://127.0.0.1:$PORT/v1/chat/completions" \
    -H 'content-type: application/json' \
    -H "x-bf-vk: $VK" \
    -d '{"model":"openai/gpt-4o-mini","messages":[{"role":"user","content":"What does Acme Pro cost, what version is the API on, who is the CEO, and what fines does the EU AI Act allow?"}]}' \
    -o "$1"
  python3 -c "import time;print('  round trip: %.0f ms' % ((time.time()-$t0)*1000))"
}

show_answer() { python3 - "$1" <<'PY'
import json,sys
c=json.load(open(sys.argv[1]))["choices"][0]["message"]["content"]
for line in c.split("\n"):
    print("  " + line)
PY
}

echo "starting mocks (no keys, no network)"
python3 "$ROOT/demo/mocks.py" >/tmp/freshgauge-mocks.log 2>&1 &
MOCK_PID=$!
rm -f "$ROOT/demo/ledger.db"* "$ROOT/demo/config.db"* "$ROOT/demo/logs.db"*
# The ledger is the demo's state, so it lives beside the app dir and is wiped per run.
# Left at the default it would survive a re-run and phase 1 would not be a cold start.
set_config db_path "\"$ROOT/demo/ledger.db\""

# ---------------------------------------------------------------- phase 1: detect
echo
echo "=== PHASE 1 — detect: the gateway audits every answer out of band"
set_config response_mode '"shadow"'
set_config grounding_mode '"off"'
start_host
ask /tmp/freshgauge-p1.json
show_answer /tmp/freshgauge-p1.json

for _ in $(seq 1 30); do
  n=$(curl -s "$ADMIN/stats" | python3 -c 'import json,sys;print(json.load(sys.stdin)["ledger"]["audits"])' 2>/dev/null || echo 0)
  [ "${n:-0}" -ge 1 ] && break
  sleep 1
done
sleep 3

echo "  verdicts from the shadow audit:"
curl -s "$ADMIN/audits" > /tmp/freshgauge-audits.json
python3 - <<'PY'
import json
a=json.load(open("/tmp/freshgauge-audits.json"))["audits"][0]
print("  audit %s  staleness %.1f  expires %s days  credits %s"
      % (a["audit_id"], a["staleness_index"], a["expires_in_days"], a["tavily_credits"]))
for c in a["claims"]:
    print("   %-11s %-13s %s" % (c["category"], c["verdict"], c["text"][:56]))
print("  report: http://127.0.0.1:%s/audit/%s.html" % (8091, a["audit_id"]))
PY
stop_host

# ---------------------------------------------------------------- phase 2: enforce
echo
echo "=== PHASE 2 — enforce: the same answer is corrected in flight from the ledger"
echo "    zero Tavily calls — the evidence was already paid for in phase 1"
set_config response_mode '"correct"'
set_config grounding_mode '"off"'
start_host
ask /tmp/freshgauge-p2.json
show_answer /tmp/freshgauge-p2.json
curl -s "$ADMIN/stats" | python3 -c 'import json,sys;d=json.load(sys.stdin);print("  corrections served from the ledger: %d (each one cost 0 Tavily credits)" % d["corrections"]);print("  credits spent this run, all of it on the background audit: %d" % d["tavily_credits"])'
stop_host

# ---------------------------------------------------------------- phase 3: prevent
echo
echo "=== PHASE 3 — prevent: the request is grounded before the model answers"
set_config response_mode '"correct"'
set_config grounding_mode '"brief"'
start_host
ask /tmp/freshgauge-p3.json
show_answer /tmp/freshgauge-p3.json
curl -s "$ADMIN/stats" | python3 -c 'import json,sys;d=json.load(sys.stdin);print("  grounded requests: %d   corrections: %d   credits: %d" % (d["grounded_requests"], d["corrections"], d["tavily_credits"]))'
stop_host

echo
echo "done — ledger, reports and counters all came from this run."
