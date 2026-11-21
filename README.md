# FreshGauge

**A freshness control plane for Bifrost: it audits every answer, corrects the ones it can prove
wrong, and grounds the ones it can anticipate — inside the gateway, not beside it.**

Bifrost guarantees *which model* answered. It says nothing about whether the answer was true last
month. FreshGauge splits each completion into atomic factual claims, verifies them against dated
evidence (Tavily), and then acts on what it learns:

| Mode | What the gateway does | Cost on the response path |
|---|---|---|
| `shadow` | audits the answer out of band; never touches it | none |
| `correct` | appends dated corrections for claims the ledger already contradicted | one indexed SQLite read, **0 Tavily credits** |
| `brief` | prepends a dated evidence brief so the model answers correctly the first time | one time-boxed Tavily search, opt-in per deployment |

Submission for the Geek Room Global AI Hackathon: **PS06 (Tavily stale-answer detector)** with the
**Bifrost integration** track satisfied in the same codebase.

---

## Verified output — one run of `./demo/demo.sh`

Real gateway (`transports/v2.5.1`, host built from source), real plugin `.so`, offline mocks for the
two upstreams. Nothing below is hand-written.

**Phase 1 — detect.** A stale answer passes through untouched; the shadow worker audits it.

```
round trip: 42 ms
Acme Pro costs $20 per user per month. The API is on v2.3.1, which still supports streaming
responses. Acme's CEO is Dana Whitfield. Under the EU AI Act, fines can reach 7% of global turnover.

audit a_76478864c937  staleness 27.3  expires 76.7 days  credits 8
 pricing     CONTRADICTED
 api_version CONTRADICTED
 leadership  CONTRADICTED
 regulation  CONTRADICTED
report: http://127.0.0.1:8091/audit/a_76478864c937.html
```

**Phase 2 — enforce.** Same answer, same question. The gateway now rewrites it in flight, from
evidence it already paid for:

```
round trip: 29 ms
Acme Pro costs $20 per user per month. …

---
**Freshness check (FreshGauge).**
- Correction: "Acme Pro costs $20 per user per month." is stale. https://acme.com/pricing says
  "Acme Pro is $35 per user per month, effective October 2026." (authority 1.00, published 2026-10-02).
- Correction: "The API is on v2.3.1, which still supports streaming responses." is stale.
  https://acme.com/changelog says "Acme API v3.0.0 is current." (authority 1.00, published 2026-10-02).
- Correction: "Acme's CEO is Dana Whitfield." is stale. https://acme.com/newsroom/leadership says
  "Acme appointed Priya Raman as CEO, replacing Dana Whitfield." (authority 1.00, published 2026-09-18).

corrections served from the ledger: 3 (each one cost 0 Tavily credits)
credits spent this run, all of it on the background audit: 8
```

**Phase 3 — prevent.** With `grounding_mode: brief` the request is rewritten before the model sees
it, so the answer arrives correct and needs no correction:

```
round trip: 38 ms
Acme Pro is $35 per user per month. The API is on v3.0.0, which is current. Acme's CEO is
Priya Raman. Under the EU AI Act, the maximum fine is 3% of global turnover.

grounded requests: 1   corrections: 0   credits: 10
```

## Why this is not a Tavily wrapper

A wrapper takes text in and gives verdicts out. It cannot do any of the following, because it never
sees the request or the response:

- **Correct in flight, for free.** Phase 2 spends zero credits: the evidence was bought once by the
  shadow worker, and the response path only reads the ledger. A sidecar would have to re-search, or
  would have to sit in the hot path and make every answer slower.
- **Prevent instead of report.** Phase 3 changes what the model is asked. Only a component that owns
  the request body can do that.
- **Learn per deployment.** The ledger is local SQLite keyed by claim text, so the second time *any*
  client asks about Acme pricing the gateway already knows. Nothing is re-fetched, nothing is shared
  with a third party.
- **Fail open by construction.** Correction is a SQLite read behind a 24-hour window; grounding is
  time-boxed (4s) and passes the request through unmodified on timeout or error. There is no
  configuration in which a Tavily outage can fail a completion.

## How it works

```
POST /v1/chat/completions
  │
  ├─ HTTPTransportPreHook ──► brief mode: Tavily (time-boxed) ──► request gains dated evidence
  │
  ├─ provider answers
  │
  └─ PostLLMHook ──► correct mode: ledger lookup ──► answer gains dated corrections   (sync, µs)
                  └─► enqueue audit ──► Tavily + authority×recency scoring ──► SQLite ledger (async)
```

- **Extraction** splits the answer into claims and assigns a category (pricing, api_version,
  leadership, regulation, limits) whose half-life `tau` decides how fast evidence decays.
- **Evidence** is fetched live and dated by the plugin; publish-date *filters* are deliberately not
  used, because the filter deletes the old article that explains why the model is wrong.
- **Scoring** is authority × recency, so a vendor page saying `$35` today outvotes a 2024 blog saying
  `$20`. The blog is outvoted, not deleted: it stays in the ledger as provenance.
- **Dedupe** is `content-<sha256[:16]>-<minute>`, so a provider retry does not produce a second audit.
- **Corrections never recurse:** the plugin's own appended block is stripped before claim extraction,
  so a corrected answer cannot spawn an audit of the correction.

## Configuration

```json
{
  "name": "freshness",
  "path": "/abs/path/bin/freshness.so",
  "config": {
    "response_mode": "correct",
    "grounding_mode": "brief",
    "correction_max_age_hours": 24,
    "max_corrections_per_answer": 3,
    "grounding_timeout_ms": 4000,
    "grounding_max_sources": 4,
    "tavily_base_url": "https://api.tavily.com",
    "tavily_api_key_env": "TAVILY_API_KEY",
    "db_path": "/abs/path/db/freshgauge.db",
    "workers": 2,
    "max_claims_per_answer": 8,
    "min_authority": 0.3,
    "max_credits_per_audit": 20,
    "listen_addr": "127.0.0.1:8091",
    "adjudicator_model": ""
  }
}
```

`adjudicator_model` is optional: when set, a second model call adjudicates stance; when empty, a
deterministic rule-based judge runs — which is what the verified run above used, so reproducing it
needs no LLM key.

## Quickstart

```bash
./setup.sh                 # rewrites bin/ and db paths for this checkout
./demo/demo.sh             # offline: mock OpenAI + mock Tavily, zero credits, no keys
```

Manual, against your own Bifrost build:

```bash
# 1. host (pinned: tag transports/v2.5.1 -> core v1.15.2 -> Go 1.27.3)
cd bifrost && git checkout transports/v2.5.1 && cd transports
mkdir -p bifrost-http/ui && echo '<p>stub</p>' > bifrost-http/ui/index.html
go build -o ../bin/bifrost-host ./bifrost-http

# 2. plugin (must mirror the host's replace directives or the loader rejects it)
cd plugin && go build -buildmode=plugin -o ../bin/freshness.so .

# 3. run
./bin/bifrost-host -app-dir demo -port 8080
curl -s localhost:8091/audits | jq
curl -s localhost:8091/audit/<audit_id>.html
```

## Surface

| Route | Purpose |
|---|---|
| `GET /health` | liveness + effective config |
| `GET /stats` | counters: searches, credits, verdict mix, corrections, grounded requests, queue depth |
| `GET /audits` | recent audits with claims and evidence |
| `GET /audit/{id}` | one audit as JSON |
| `GET /audit/{id}.html` | server-rendered report, no build step |
| `POST /audit` | audit arbitrary text (paste an answer, get verdicts) — needs no LLM key |

## Limitations, stated plainly

1. **Correction is non-streaming, but streaming is audited.** Deltas are assembled per request and
   audited once at `finish_reason`; a stream is never rewritten, because a delta has no finished
   message to amend. Verified: 4 SSE chunks through the gateway → 0 panics, exactly one assembled
   audit (`a_189f4675f869`, 4 claims), 0 corrections.
2. **Grounding is the only mode with a network hop.** Measured against local mocks it is under 40 ms
   round trip; a live Tavily search adds real latency that this repo has **not** measured (no key was
   available). It is opt-in, time-boxed at 4s, and fail-open.
3. **The audit listener is not behind Bifrost virtual-key auth.** Bifrost mounts
   `HTTPTransportPreHook` only on the inference route group, so a plugin cannot claim
   `/v1/freshness/*`; the path falls through to the UI catch-all (verified against the running host:
   it returned the stub UI). The listener binds `127.0.0.1` and rejects non-loopback callers.
4. **No audit id in response headers.** `HTTPTransportResponseHeadersHook` exists, but every call site
   of `runTransportResponseHeadersHooks` is inside the pre-auth interceptor block
   (`handlers/middlewares.go:839-942`) — it fires on short-circuits and errors, never on a normal
   `200`. The hook was removed rather than shipped as a feature that cannot appear.

## Design decisions that came from running it

- **A current price is not stale.** A pricing page lists many models and many price kinds. The
  judge gates on subject, model version and price kind before comparing numbers, so a batch rate
  or a different model's row can no longer contradict a correct input price. Verified live against
  anthropic.com: `$15/M input` CONTRADICTED, `$2/M input` SUPPORTED, same page, one search.
- **A stream chunk is not a message.** `BifrostResponseChoice` embeds `*ChatNonStreamResponseChoice`;
  on a stream chunk that embed is nil, so reading `.Message` panicked once per chunk (the host
  recovered it, which hides the bug in logs). Fixed with an explicit embed check plus delta
  assembly, both covered by tests.
- **An appointee is the fact.** "Appointed Priya Raman as CEO, replacing Dana Whitfield" was scored
  CONTRADICTED for the claim *Priya Raman is CEO*, because the sentence also names a second person.
  That inverted verdict then became a live correction — the worst kind of bug in an enforcement
  layer. Fixed by resolving who is installed into the role before comparing, with a regression test.
- **Sentence splitting is correctness, not cosmetics.** A naive `[.!?]` split turns `v2.3.1` into
  `v2`, a claim nothing can verify.
- **Publish-date filters are a trap.** `time_range` deletes the old article that agrees with the
  stale answer, i.e. the evidence that explains why the model is wrong.
- **`tau` for pricing was wrong at 30 days.** A 39-day-old vendor price page scored 0.27, failed the
  0.35 vote floor, and reported a plainly stale price as `UNVERIFIABLE`. Abstaining on decisive
  evidence is worse than a generous half-life; pricing now decays at 120 days.
- **Failover dedupe.** `PostLLMHook` fires once per attempt, so a provider retry would duplicate an
  audit; the dedupe key is the content hash bucketed by minute.
- **A fresh checkout has no `db/`.** `store.Open` creates its parent directory, so a clean unzip
  cannot hit `unable to open database file (14)`.
- **Fixture dates must be relative.** Absolute dates in a test pass on the day they are written and
  fail the next morning once they age past `tau`.

## Test status

```
ok  github.com/harishkotra/freshgauge            # correction stripping, claim normalisation, stream assembly
ok  github.com/harishkotra/freshgauge/extract    # decimal-aware splitting, claim dedupe
ok  github.com/harishkotra/freshgauge/score      # dated contradiction beats old agreement
ok  github.com/harishkotra/freshgauge/auditor    # end-to-end against a fake Tavily, leadership regressions
ok  github.com/harishkotra/freshgauge/store      # ledger reuse: stance filter, age window, missing db dir
```

## Not done

- `bench/claims.csv` exists but is **unlabeled** — no precision/recall numbers are claimed anywhere in
  this repo. The demo is evidence of behavior, not accuracy.
- No upstream PR to Bifrost; the plugin builds against `core v1.15.2` unchanged.
- No Docker/compose packaging; the reproducible path is `setup.sh` + `demo/demo.sh`, with prebuilt
  binaries in `bin/` and Go 1.27.3 only needed for a rebuild.

## Demo video

`video/freshgauge-demo.mp4` — 82 seconds, 1920x1080, narrated. Regenerate it with:

```bash
uv venv video/.venv --python 3.12
uv pip install --python video/.venv/bin/python edge-tts pillow
video/.venv/bin/python video/narrate.py   # narration (edge-tts)
video/.venv/bin/python video/make.py      # frames + report screenshots + mux
```

The report screenshots come from the plugin's own HTML report; the terminal frames are rendered
from the same output `./demo/demo.sh` and `./demo/live.sh` print. Nothing in the video is mocked up
by hand.
