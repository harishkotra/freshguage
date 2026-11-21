#!/usr/bin/env python3
"""Generate the demo narration with edge-tts (natural neural voice)."""
import asyncio
import os
import sys

import edge_tts

VOICE = os.environ.get("VO_VOICE", "en-US-AndrewMultilingualNeural")
RATE = os.environ.get("VO_RATE", "")
OUT = os.path.join(os.path.dirname(__file__), "vo")

LINES = {
    "s1": "Ask a model what something costs, and you get an answer from its training data. "
          "This one is two years out of date. Nothing in the stack notices.",
    "s2": "FreshGauge runs inside the Bifrost gateway, as a Go plugin. It pulls the factual "
          "claims out of every answer, and checks each one against live sources.",
    "s3": "Every verdict keeps its evidence. The exact quote, the publish date, how much "
          "authority the source has, and a content hash. Notice the twenty twenty four blog "
          "post agrees with the stale answer, and still loses to the vendor's own dated page.",
    "s4": "Then it stops being a report. In correct mode, the gateway appends dated corrections "
          "to the answer while it is in flight, using its own ledger. No new search. No added latency.",
    "s5": "In brief mode, it grounds the request before the model answers, so the answer comes "
          "out current in the first place.",
    "s6": "Same engine, live Tavily, real vendor pages. A stale price gets contradicted. "
          "A current price gets supported. No false alarm.",
    "s7": "One command, one plugin, three modes. Detect, enforce, prevent. FreshGauge treats "
          "freshness as a control plane, not a report.",
}


async def main():
    os.makedirs(OUT, exist_ok=True)
    for key, text in LINES.items():
        path = os.path.join(OUT, key + ".mp3")
        kwargs = {"rate": RATE} if RATE else {}
        # Some voice/text combinations return no audio at all; fall back rather than fail the run.
        for voice in [VOICE, "en-US-AriaNeural", "en-US-GuyNeural", "en-US-AndrewNeural"]:
            try:
                await edge_tts.Communicate(text, voice, **kwargs).save(path)
                print(key, voice, os.path.getsize(path), "bytes")
                break
            except Exception as exc:
                print(key, voice, "failed:", type(exc).__name__)
                await asyncio.sleep(1.5)
        else:
            sys.exit("no voice could render " + key)
        await asyncio.sleep(1.0)


if __name__ == "__main__":
    asyncio.run(main())
