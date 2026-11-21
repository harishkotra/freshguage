# FreshGauge — run it yourself

Prebuilt for **macOS arm64**. No Go toolchain, no network needed for the offline demo.
Everything below runs from the folder you unzipped.

## 1. Unblock the binaries

```bash
cd freshgauge
chmod +x bin/bifrost-host setup.sh demo/demo.sh demo/live.sh
./setup.sh
```

`setup.sh` rewrites the absolute paths inside `demo/config*.json` to wherever you unzipped, so
nothing is hardcoded to my machine.

macOS will quarantine downloaded binaries. If `bin/bifrost-host` refuses to start:

```bash
xattr -d com.apple.quarantine bin/bifrost-host
```

## 2. Offline demo (no key, no credits, ~60 seconds)

```bash
./demo/demo.sh
```

The script runs three phases against the same question, restarting the gateway between them so each
phase is a different plugin configuration:

1. **detect** (`response_mode: shadow`, `grounding_mode: off`) — the stale answer passes through
   untouched and the shadow worker audits it: 4/4 CONTRADICTED, 8 credits.
2. **enforce** (`response_mode: correct`) — the same answer comes back with dated corrections
   appended, served from the ledger: 3 corrections, 0 further credits.
3. **prevent** (`grounding_mode: brief`) — the request is grounded before the model answers, so the
   answer is born correct and needs no correction.

Expected shape of phase 1:

```
audit a_xxxxxxxx  staleness 27.3  expires 76.7 days  credits 8
  pricing     CONTRADICTED  Acme Pro costs $20 per user per month.
  api_version CONTRADICTED  ...
  leadership  CONTRADICTED  ...
  regulation  CONTRADICTED  ...
report: http://127.0.0.1:8091/audit/<id>.html
```

In the report, note the 2024 blog **agrees** with the stale answer (stance `1`, authority 0.4) and
still loses to the dated vendor page (stance `-1`, authority 1.0) — that is the whole argument,
visible in one line. The ledger keeps both.

## 3. Live Tavily (real web, real credits)

```bash
cp .env.example .env
# edit .env -> TAVILY_API_KEY=tvly-...
./setup.sh
./demo/live.sh
```

`live.sh` needs **no LLM key**. It audits text you hand it through `POST /audit`, which is the honest
demo of the product: give it an answer, it tells you which claims are stale and why.

Pass your own text:

```bash
./demo/live.sh "Acme Pro costs \$20/mo. The API is on v2.3.1."
```

Then inspect:

```bash
curl -s localhost:8091/audits | jq
curl -s localhost:8091/stats  | jq
open http://127.0.0.1:8091/audit/<id>.html
```

## 4. Recording the video

The demo is terminal-driven, so a screen recording with no face works:

1. `./demo/demo.sh` — let it print the evidence table, hold on it.
2. `open http://127.0.0.1:8091/audit/<id>.html` — scroll the report.
3. `./demo/live.sh "..."` with a claim you know is stale — shows real Tavily credits/latency.

Beat sheet and copy are in `DECK.md`.

## What is deliberately not in here

- **No `POST /v1/freshness/*` route.** Bifrost mounts `HTTPTransportPreHook` only on the inference
  route group, so the plugin owns a loopback listener (`127.0.0.1:8091`) instead. It does **not**
  inherit virtual-key auth; it rejects non-loopback callers.
- **No audit id in response headers.** `HTTPTransportResponseHeadersHook` only fires inside the
  pre-auth interceptor block (short-circuits, errors), never on a normal `200`.
- **No accuracy numbers.** `bench/claims.csv` is a template with 4 example rows, not a labeled
  benchmark. Nothing in this repo claims precision/recall.

## Rebuilding from source

`plugin/` is the full source. The host is stock Bifrost at `transports/v2.5.1`, and the plugin must
be built with the same Go toolchain and the same `replace` directives:

```bash
# Go 1.27.3 is required by core v1.15.2
export PATH=$HOME/sdk/go1.27.3/bin:$PATH
git clone --depth 1 --branch transports/v2.5.1 https://github.com/maximhq/bifrost.git
cd bifrost/transports && mkdir -p bifrost-http/ui && echo '<p>stub</p>' > bifrost-http/ui/index.html
go build -o ../../bin/bifrost-host ./bifrost-http

cd ../../plugin && go build -buildmode=plugin -o ../bin/freshness.so .
```

Skip the rebuild unless you change the plugin. The shipped pair is already matched.
