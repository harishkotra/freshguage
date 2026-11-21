#!/usr/bin/env bash
# Live mode: real Tavily, no mocks, no LLM key required.
#
#   cp .env.example .env      # paste TAVILY_API_KEY
#   ./setup.sh
#   ./demo/live.sh
#
# It starts the gateway with config.live.json and audits a pasted answer through
# POST /audit. That endpoint needs no model provider - FreshGauge is doing the work.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PORT="${PORT:-8080}"
ADMIN="${ADMIN:-8091}"

[ -f "$ROOT/.env" ] || { echo "missing .env (cp .env.example .env, then paste your key)"; exit 1; }
set -a; . "$ROOT/.env"; set +a
[ -n "${TAVILY_API_KEY:-}" ] || { echo "TAVILY_API_KEY empty in .env"; exit 1; }

CONFIG="${CONFIG:-$ROOT/demo/config.live.json}"
[ -f "$CONFIG" ] || { echo "missing config: $CONFIG"; exit 1; }
# The host reads <app-dir>/config.json, so the live config has to be installed there.
cp -f "$ROOT/demo/config.json" "$ROOT/demo/config.demo.bak" 2>/dev/null || true
cp -f "$CONFIG" "$ROOT/demo/config.json"
cleanup() {
  [ -n "${HOST_PID:-}" ] && kill "$HOST_PID" 2>/dev/null || true
  [ -f "$ROOT/demo/config.demo.bak" ] && mv -f "$ROOT/demo/config.demo.bak" "$ROOT/demo/config.json"
}
trap cleanup EXIT

rm -f "$ROOT/db/freshgauge.db" "$ROOT/demo/config.db"* "$ROOT/demo/logs.db"*

"$ROOT/bin/bifrost-host" -app-dir "$ROOT/demo" -port "$PORT" -log-level info >/tmp/freshgauge-live.log 2>&1 &
HOST_PID=$!

for _ in $(seq 1 40); do
  grep -q "plugin status: freshness - active" /tmp/freshgauge-live.log 2>/dev/null && break
  sleep 1
done
grep -q "plugin status: freshness - active" /tmp/freshgauge-live.log \
  || { echo "plugin did not load; see /tmp/freshgauge-live.log"; exit 1; }

curl -s "http://127.0.0.1:$ADMIN/health" | python3 -c 'import json,sys;d=json.load(sys.stdin);print("health:",d["status"],"| tavily key:",d["tavily"])'

DEFAULT_TEXT='Acme Pro costs $20 per user per month. The API is on v2.3.1, which still supports streaming responses. "
  "The CEO of Acme is Dana Whitfield. Under the EU AI Act, fines can reach 7% of global turnover.'
TEXT="${1:-$DEFAULT_TEXT}"

echo "== auditing a stale answer with the real Tavily API"
curl -sS -X POST "http://127.0.0.1:$ADMIN/audit" \
  -H 'content-type: application/json' \
  --data-binary "$(python3 -c 'import json,sys; print(json.dumps({"text": sys.argv[1]}))' "$TEXT")" \
  >/tmp/freshgauge-submit.json
cat /tmp/freshgauge-submit.json; echo

AUDIT_ID="$(python3 -c 'import json;print(json.load(open("/tmp/freshgauge-submit.json"))["audit_id"])')"
echo "audit_id: $AUDIT_ID"
echo "== waiting for the shadow auditor (real Tavily searches)"
for _ in $(seq 1 60); do
  curl -s "http://127.0.0.1:$ADMIN/audit/$AUDIT_ID" > /tmp/freshgauge-audit.json
  python3 -c 'import json,sys;d=json.load(open("/tmp/freshgauge-audit.json"));sys.exit(0 if d.get("status") not in ("pending","running") else 1)' && break
  sleep 2
done

python3 /Users/shk/geekroom-freshgauge/demo/print_audit.py /tmp/freshgauge-audit.json
echo
echo "report: http://127.0.0.1:$ADMIN/audit/$AUDIT_ID.html"
if [ "${KEEP:-0}" = "1" ]; then
  echo "(KEEP=1: gateway left running on :8080, admin on :$ADMIN)"
fi
