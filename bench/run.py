#!/usr/bin/env python3
"""Drive the labelled bench through a running FreshGauge listener and record verdicts.

  ./demo/live.sh                 # in one terminal (or demo.sh with mocks)
  python3 bench/run.py           # writes bench/verdicts.csv
  python3 bench/score.py         # precision / recall / false-stale

Each row is audited as a standalone sentence so one claim cannot be rescued by its neighbours.
Skips the 4 example rows and anything without claim_text.
"""
import csv
import json
import sys
import time
import urllib.request
from pathlib import Path

BENCH = Path(__file__).resolve().parent
ADMIN = "http://127.0.0.1:8091"


def post(path, payload):
    req = urllib.request.Request(
        ADMIN + path,
        data=json.dumps(payload).encode(),
        headers={"content-type": "application/json"},
        method="POST",
    )
    return json.loads(urllib.request.urlopen(req, timeout=60).read())


def get(path):
    return json.loads(urllib.request.urlopen(ADMIN + path, timeout=30).read())


def verdict_for(claim_text, tries=40):
    started = post("/audit", {"text": claim_text})
    aid = started.get("audit_id") or started.get("id")
    if not aid:
        return "", ""
    for _ in range(tries):
        time.sleep(0.75)
        try:
            a = get(f"/audit/{aid}")
        except Exception:
            continue
        claims = a.get("claims") or []
        if not claims:
            continue
        for c in claims:
            if c.get("text", "").strip() == claim_text.strip() or len(claims) == 1:
                return c.get("verdict", ""), c.get("category", "")
    return "", ""


def main() -> int:
    rows = list(csv.DictReader((BENCH / "claims.csv").open()))
    out = []
    for r in rows:
        cid = (r.get("claim_id") or "").strip()
        text = (r.get("claim_text") or "").strip()
        if not cid or not text or "schema demo only" in (r.get("notes") or ""):
            continue
        try:
            v, cat = verdict_for(text)
        except Exception as e:  # a dead listener should stop the run, not look like abstention
            print(f"{cid}: request failed: {e}")
            return 1
        print(f"{cid} {cat:12s} {v or 'NO-VERDICT':14s} {text[:60]}")
        out.append({"claim_id": cid, "verdict": v, "category": cat or r.get("category", "")})
    with (BENCH / "verdicts.csv").open("w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=["claim_id", "verdict", "category"])
        w.writeheader()
        w.writerows(out)
    print(f"\nwrote bench/verdicts.csv ({len(out)} rows)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
