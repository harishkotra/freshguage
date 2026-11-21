#!/usr/bin/env python3
"""Print one FreshGauge audit as plain terminal lines (used by demo/live.sh)."""
import json
import sys

path = sys.argv[1] if len(sys.argv) > 1 else "/tmp/freshgauge-audit.json"
d = json.load(open(path))
print()
print("status %s   staleness %s   credits %s" % (
    d.get("status"), d.get("staleness_index"), d.get("tavily_credits", d.get("credits_used"))))
for c in d.get("claims", []):
    print("  %-12s %-14s %s" % (c.get("category", ""), c.get("verdict", ""), c.get("text", "")))
    for e in c.get("evidence", []):
        if not e.get("quote"):
            continue
        pub = (e.get("published_date") or e.get("published") or "undated")[:10]
        print("      %s  authority %.2f  stance %+d  %s" % (
            pub, e.get("authority", 0), e.get("stance", 0), e.get("url", "")))
        print('      "%s"' % e["quote"][:120])
