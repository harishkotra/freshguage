#!/usr/bin/env python3
"""Turn labelled claims + audit verdicts into the numbers the README refuses to guess.

Inputs
  bench/claims.csv    label columns: is_true_now (true/false), label_url, label_quote, adversarial
  bench/verdicts.csv  produced by bench/run.py: claim_id,verdict,staleness_index,credits

Positive class = "stale", because that is what the product claims to detect:
  a claim is stale when the answer asserted it and it is not true now.

  precision = of the claims we called CONTRADICTED, how many were really stale
  recall    = of the claims that really were stale, how many we caught
  false-stale rate = of the claims that were still true, how many we wrongly called stale

   python3 bench/score.py
"""
import csv
import sys
from pathlib import Path

BENCH = Path(__file__).resolve().parent


def truthy(v: str) -> bool:
    return v.strip().lower() in {"1", "true", "t", "yes", "y"}


def main() -> int:
    claims_path, verdicts_path = BENCH / "claims.csv", BENCH / "verdicts.csv"
    if not claims_path.exists():
        print("missing bench/claims.csv")
        return 1
    if not verdicts_path.exists():
        print("missing bench/verdicts.csv - run bench/run.py first (needs a Tavily key)")
        return 1

    claims = {}
    for r in csv.DictReader(claims_path.open()):
        cid = (r.get("claim_id") or "").strip()
        if not cid or not (r.get("claim_text") or "").strip():
            continue
        if "schema demo only" in (r.get("notes") or ""):
            continue
        label = (r.get("is_true_now") or "").strip().lower()
        if label not in {"true", "false"}:
            continue
        claims[cid] = label == "true"  # is_still_true

    verdicts = {}
    for r in csv.DictReader(verdicts_path.open()):
        verdicts[(r["claim_id"] or "").strip()] = (r.get("verdict") or "").strip().upper()

    pairs = [(cid, still_true, verdicts[cid]) for cid, still_true in claims.items() if cid in verdicts]
    if not pairs:
        print("no overlap between labels and verdicts; check claim_id joins")
        return 1

    tp = sum(1 for _, t, v in pairs if not t and v == "CONTRADICTED")
    fp = sum(1 for _, t, v in pairs if t and v == "CONTRADICTED")
    fn = sum(1 for _, t, v in pairs if not t and v != "CONTRADICTED")
    stale = sum(1 for _, t, _ in pairs if not t)
    fresh = sum(1 for _, t, _ in pairs if t)

    prec = tp / (tp + fp) if tp + fp else float("nan")
    rec = tp / (tp + fn) if tp + fn else float("nan")
    fsr = fp / fresh if fresh else float("nan")

    print(f"labelled claims : {len(pairs)}   (stale {stale}, still-true {fresh})")
    print(f"CONTRADICTED    : {tp + fp}")
    print(f"precision       : {prec:.3f}")
    print(f"recall          : {rec:.3f}")
    print(f"false-stale rate: {fsr:.3f}   <- share of true claims wrongly flagged")
    abstained = sum(1 for _, _, v in pairs if v in {"UNVERIFIABLE", "UNKNOWN", ""})
    print(f"abstentions     : {abstained}  ({abstained / len(pairs):.0%} of rows)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
