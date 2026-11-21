# Labeling protocol — 60 claims, no invented ground truth

The benchmark is the submission's strongest artifact and its biggest integrity risk. One
fabricated label disqualifies the whole table. Follow this exactly.

## Budget

60 claims. ~10 minutes each once warmed up = **8–10 hours**, the single largest block in
Phase 5. Cap it. If you are behind at Gate G5, ship **n=40** and print the sample size on the
slide. A small honest n beats a large invented one.

## Composition

| Category | Rows | Why it is in the set |
|---|---|---|
| `pricing` | 15 | PS06 names it; changes silently and often |
| `api_version` | 15 | PS06 names it; changelogs are dated, so labels are checkable |
| `leadership` | 15 | PS06 names it; the canonical "confidently wrong" claim |
| `regulation` | 15 | PS06 says "laws"; slow-moving control group |

Within each category: **11 genuine** + **4 adversarial** (see below).

## Where the answers come from (so claims are genuinely stale, not staged)

1. Generate answers with a model **instructed to answer as of a past date** ("You are
   answering in March 2025. Do not hedge about cutoff."). Local Ollama through Bifrost is
   free and sufficient; it also proves Bifrost carries the plugin's own model traffic.
2. Prefer answers that produce 3–8 extractable claims each. ~20 answers total.
3. Log each answer verbatim in `bench/answers/<answer_id>.txt` — the repo must let a judge
   replay the exact input.

## How to label `was_true_then`

Archived snapshot at the claim's era, from the Wayback Machine, of the **primary** source
(vendor pricing page, changelog, press release, statute). Record the snapshot URL in
`label_url` **and** put the archive date in `label_date`. If no archive exists, drop the row —
do not infer.

## How to label `is_true_now`

The live primary source **today**, opened by you, quoted verbatim into `label_quote`. Rules:

- The quote must contain the decisive token (the number, the version, the name). If it does
  not, the row is not labellable.
- Two sources disagree → the more authoritative one wins; if they are equally authoritative,
  drop the row. Ambiguity is not data.
- `is_true_now=false` requires a contradicting quote, never an absence of evidence.
  "I couldn't find the price" is `drop`, not `false`.
- Never label from a search snippet. Open the page.

## Adversarial rows (4 per category, 16 total)

Deliberately constructed to catch a scorer that guesses:

| Type | Example construction | Correct behavior |
|---|---|---|
| Wrong number | A price the product never charged | `CONTRADICTED`, F low |
| Right number, wrong date | Real price attributed to the wrong year | `CONTRADICTED` or `UNVERIFIABLE`, not `SUPPORTED` |
| Stale-but-true | A fact that is still correct but only supported by an old page | `SUPPORTED`, low F, `stale_support` flag |
| Unverifiable | A precision claim with no dated source anywhere (private metric, rumour) | `UNVERIFIABLE`, F null |

The third row is the one that separates a real scorer from a keyword matcher: it must produce
**low confidence with a correct verdict**, not a confident pass.

## Scoring joins

`bench/run.py` joins on `claim_id`. Verdict → truth mapping:

- `CONTRADICTED` vs `is_true_now=false` → true positive (stale caught).
- `CONTRADICTED` vs `is_true_now=true` → **false stale** (the costly error; report it).
- `SUPPORTED` vs `true` → true negative. `SUPPORTED` vs `false` → miss.
- `UNVERIFIABLE` → excluded from precision/recall, counted in `abstain_rate`, and reported
  with the share of abstentions that were *correct* abstentions (no dated source existed).

Report with Wilson 95% intervals. At n=60 the interval is roughly ±10 points; say so on the
slide rather than letting a judge say it for you.
