#!/usr/bin/env bash
# Makes this checkout runnable from wherever it was unzipped.
# Rewrites the absolute paths baked into the demo configs, creates the db dir,
# and checks that the plugin/binary pair is present.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
mkdir -p "$ROOT/db"

[ -x "$ROOT/bin/bifrost-host" ] || { echo "MISSING bin/bifrost-host"; exit 1; }
[ -f "$ROOT/bin/freshness.so" ] || { echo "MISSING bin/freshness.so"; exit 1; }
chmod +x "$ROOT/bin/bifrost-host"

python3 - "$ROOT" <<'PY'
import json, sys, os
root = sys.argv[1]
for name in ("config.json", "config.live.json"):
    p = os.path.join(root, "demo", name)
    if not os.path.exists(p):
        continue
    d = json.load(open(p))
    for pl in d.get("plugins", []):
        if pl.get("name") != "freshness":
            continue
        cfg = pl.setdefault("config", {})
        cfg["db_path"] = os.path.join(root, "db", "freshgauge.db")
        pl["path"] = os.path.join(root, "bin", "freshness.so")
    json.dump(d, open(p, "w"), indent=2)
    print("patched", name)
PY

# The host writes its own state next to the app dir.
rm -f "$ROOT/demo/config.db"* "$ROOT/demo/logs.db"* 2>/dev/null || true

if [ -f "$ROOT/.env" ]; then
  echo "found .env"
else
  echo "no .env yet - offline demo works without it, live mode needs TAVILY_API_KEY"
fi

echo "ready. next:  ./demo/demo.sh   (offline)   or   ./demo/live.sh   (real Tavily)"
