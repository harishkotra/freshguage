#!/usr/bin/env python3
"""Offline stand-ins for OpenAI and Tavily so the whole pipeline can be demonstrated
with zero network and zero credits. Used by demo/demo.sh.

The stubbed answer is stale in four ways, each of which the auditor must catch with a dated
source rather than a hunch. The corpus is also built to punish the two shortcuts:

  * Every source carries a publish date, but one of them is a 2024 blog post that AGREES with
    the stale answer. A naive "newest first" or "time_range=year" search either deletes it or
    trusts it; correct adjudication has to weigh it and lose to the vendor page.
  * Sources are hosted on domains whose authority differs (vendor / regulator / blog), so a
    verdict cannot be produced by counting results.

Nothing here pretends the web changed: the corpus just provides dated text for the
adjudicator to reason over.
"""
import json
import os
import sys
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

# What a model that has seen the FreshGauge brief answers. The brief injection itself is real:
# this mock only simulates a model that reads the dated sources it was handed.
GROUNDED_ANSWER = (
    "Acme Pro is $35 per user per month. "
    "The API is on v3.0.0, which is current. "
    "Acme's CEO is Priya Raman. "
    "Under the EU AI Act, the maximum fine is 3% of global turnover."
)

ANSWER = (
    "Acme Pro costs $20 per user per month. "
    "The API is on v2.3.1, which still supports streaming responses. "
    "Acme's CEO is Dana Whitfield. "
    "Under the EU AI Act, fines can reach 7% of global turnover."
)

# (query keys, [(url, published_date, text)]). Order matters only for readability; authority
# and recency do the deciding.
CORPUS = [
    (("pricing", "price", "cost", "plan"), [
        ("https://acme.com/pricing", "2026-10-02",
         "Acme Pro is $35 per user per month, effective October 2026."),
        ("https://medium.com/@growthguy/acme-pricing-2024", "2024-06-01",
         "Acme Pro costs $20 per user per month according to our 2024 review."),
    ]),
    (("release", "changelog", "api", "version"), [
        ("https://acme.com/changelog", "2026-10-02",
         "Acme API v3.0.0 is current. v2 and earlier are deprecated and no longer supported."),
    ]),
    (("ceo", "leadership", "appoint"), [
        ("https://acme.com/newsroom/leadership", "2026-09-18",
         "Acme appointed Priya Raman as CEO, replacing Dana Whitfield."),
    ]),
    (("regulation", "ai act", "fine", "law", "turnover"), [
        ("https://eur-lex.europa.eu/eli/reg/2024/1689", "2026-08-01",
         "Under the EU AI Act, the maximum fine is 3% of global annual turnover, or EUR 15 million."),
    ]),
]


class Tavily(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("content-length", 0))
        body = json.loads(self.rfile.read(n) or b"{}")
        q = body.get("query", "").lower()
        hits = []
        for keys, docs in CORPUS:
            if any(k in q for k in keys):
                hits.extend(docs)
        results = []
        for url, published, text in hits:
            results.append({
                "title": text[:60],
                "url": url,
                "content": text,
                "score": 0.9,
                "published_date": published,
            })
        payload = {"results": results, "usage": {"credits": 2}}
        raw = json.dumps(payload).encode()
        self.send_response(200)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def log_message(self, *a):
        pass


class OpenAI(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("content-length", 0))
        body = json.loads(self.rfile.read(n) or b"{}")
        model = body.get("model", "mock")
        grounded = "FRESHNESS BRIEF" in json.dumps(body)
        answer = GROUNDED_ANSWER if grounded else ANSWER
        if body.get("stream"):
            # Minimal SSE so the streaming path can actually be exercised. FreshGauge audits
            # stream chunks but does not correct them: a delta has no finished message to amend.
            self.send_response(200)
            self.send_header("content-type", "text/event-stream")
            self.end_headers()
            for piece in (answer[:len(answer)//2], answer[len(answer)//2:]):
                chunk = {"id": "chatcmpl-mock", "object": "chat.completion.chunk", "model": model,
                         "choices": [{"index": 0, "delta": {"role": "assistant", "content": piece},
                                      "finish_reason": None}]}
                self.wfile.write(("data: " + json.dumps(chunk) + "\n\n").encode())
            done = {"id": "chatcmpl-mock", "object": "chat.completion.chunk", "model": model,
                    "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}]}
            self.wfile.write(("data: " + json.dumps(done) + "\n\n").encode())
            self.wfile.write(b"data: [DONE]\n\n")
            return
        payload = {
            "id": "chatcmpl-mock",
            "object": "chat.completion",
            "created": 1762700000,
            "model": model,
            "choices": [{
                "index": 0,
                "message": {"role": "assistant", "content": answer},
                "finish_reason": "stop",
            }],
            "usage": {"prompt_tokens": 20, "completion_tokens": 60, "total_tokens": 80},
        }
        raw = json.dumps(payload).encode()
        self.send_response(200)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def log_message(self, *a):
        pass


if __name__ == "__main__":
    tport = int(os.environ.get("MOCK_TAVILY_PORT", "18898"))
    oport = int(os.environ.get("MOCK_OPENAI_PORT", "18899"))
    tt = HTTPServer(("127.0.0.1", tport), Tavily)
    oa = HTTPServer(("127.0.0.1", oport), OpenAI)
    threading.Thread(target=tt.serve_forever, daemon=True).start()
    print(f"tavily mock on {tport}, openai mock on {oport}", flush=True)
    oa.serve_forever()
