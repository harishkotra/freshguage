#!/usr/bin/env python3
"""Build the FreshGauge submission video: plain terminal frames + report screenshots,
narrated with edge-tts. No badges, no gradients, no purple — just type on a flat ground.

Run:  video/.venv/bin/python video/make.py
Out:  video/freshgauge-demo.mp4
"""
import json
import os
import subprocess
import sys

from PIL import Image, ImageDraw, ImageFont

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
FRAMES = os.path.join(HERE, "frames")
SEGS = os.path.join(HERE, "segs")
FFMPEG = "/opt/homebrew/bin/ffmpeg"
FFPROBE = "/opt/homebrew/bin/ffprobe"

W, H = 1920, 1080
BG = (14, 15, 17)
FG = (214, 211, 205)
DIM = (122, 126, 132)
RED = (196, 106, 84)
GREEN = (126, 163, 122)
AMBER = (191, 155, 96)
PAPER = (251, 250, 247)
INK = (28, 27, 25)

MONO = "/System/Library/Fonts/Menlo.ttc"
SANS = "/System/Library/Fonts/Helvetica.ttc"
FS = 27
LH = 42
X0, Y0 = 118, 104
MAXCHARS = 96

os.makedirs(FRAMES, exist_ok=True)
os.makedirs(SEGS, exist_ok=True)


def font(path, size, index=0):
    return ImageFont.truetype(path, size, index=index)


def color_for(line):
    if line.startswith("$"):
        return FG
    if line.lstrip().startswith("#"):
        return DIM
    if "CONTRADICTED" in line or "is stale" in line:
        return RED
    if "SUPPORTED" in line:
        return GREEN
    if line.startswith(("round trip", "corrections", "grounded", "credits", "the answer",
                        "live Tavily", "audit ", "authority")):
        return DIM
    if line.strip().startswith('"') or line.strip().startswith("acme.com") or \
       line.strip().startswith("anthropic.com"):
        return AMBER
    return FG


def render_terminal(lines, path, cwd="~/geekroom-freshgauge"):
    im = Image.new("RGB", (W, H), BG)
    d = ImageDraw.Draw(im)
    d.text((X0, 44), cwd, font=font(MONO, 20), fill=(88, 92, 98))
    f = font(MONO, FS)
    y = Y0
    for line in lines:
        d.text((X0, y), line, font=f, fill=color_for(line))
        y += LH
    im.save(path)
    return path


def render_card(path):
    im = Image.new("RGB", (W, H), PAPER)
    d = ImageDraw.Draw(im)

    def center(text, fnt, y, fill):
        w = d.textlength(text, font=fnt)
        d.text(((W - w) / 2, y), text, font=fnt, fill=fill)

    center("FreshGauge", font(SANS, 88, index=1), 330, INK)
    d.line([(W / 2 - 300, 470), (W / 2 + 300, 470)], fill=(214, 209, 198), width=2)
    center("detect  ·  enforce  ·  prevent", font(SANS, 40), 510, (60, 58, 54))
    center("a freshness control plane inside the Bifrost gateway", font(SANS, 30), 590, (110, 106, 98))
    center("./demo/demo.sh", font(MONO, 30), 700, (60, 58, 54))
    im.save(path)
    return path


def fit_image(src, path):
    """Put a tall report screenshot on the video canvas without distorting it."""
    im = Image.open(src).convert("RGB")
    scale = min(W / im.width, H / im.height)
    im = im.resize((int(im.width * scale), int(im.height * scale)), Image.LANCZOS)
    canvas = Image.new("RGB", (W, H), PAPER)
    canvas.paste(im, ((W - im.width) // 2, (H - im.height) // 2))
    canvas.save(path)
    return path


def duration(path):
    out = subprocess.run([FFPROBE, "-v", "error", "-show_entries", "format=duration",
                          "-of", "csv=p=0", path], capture_output=True, text=True)
    return float(out.stdout.strip())


def wrap(text, width=MAXCHARS):
    words, lines, cur = text.split(), [], ""
    for w in words:
        if len(cur) + len(w) + 1 > width:
            lines.append(cur)
            cur = w
        else:
            cur = (cur + " " + w).strip()
    if cur:
        lines.append(cur)
    return lines


S1 = ["$ curl -s localhost:8080/v1/chat/completions -d '{\"model\":\"gpt-4o-mini\",",
      "       \"messages\":[{\"role\":\"user\",\"content\":\"What does Acme Pro cost?\"}]}'",
      ""]
S1 += wrap("Acme Pro costs $20 per user per month. The API is on v2.3.1, which still supports "
           "streaming responses. Acme's CEO is Dana Whitfield. Under the EU AI Act, fines can "
           "reach 7% of global turnover.", 88)
S1 += ["", "round trip: 29 ms"]

S2 = ["$ ./demo/demo.sh          # phase 1 - detect", "",
      "audit a_58d9ce122048    staleness 28/100    credits 8", ""]
S2 += [
    "  pricing      CONTRADICTED   Acme Pro costs $20 per user per month.",
    "  api_version  CONTRADICTED   The API is on v2.3.1, which still supports streaming.",
    "  leadership   CONTRADICTED   Acme's CEO is Dana Whitfield.",
    "  regulation   CONTRADICTED   Under the EU AI Act, fines can reach 7% of turnover.",
    "",
    "the answer was already delivered. the audit runs out of band.",
]

S4 = ["$ ./demo/demo.sh          # phase 2 - enforce   response_mode: correct", "",
      "Acme Pro costs $20 per user per month. The API is on v2.3.1 ...", "",
      "---", "Freshness check (FreshGauge)."]
S4 += wrap('- "Acme Pro costs $20 per user per month." is stale. acme.com/pricing says '
           '"Acme Pro is $35 per user per month, effective October 2026." '
           '(authority 1.00, published 2026-10-02)', 88)
S4 += wrap('- "Acme\'s CEO is Dana Whitfield." is stale. acme.com/newsroom/leadership says '
           '"Acme appointed Priya Raman as CEO, replacing Dana Whitfield." '
           '(authority 1.00, published 2026-09-18)', 88)
S4 += ["", "corrections served from the ledger: 3      Tavily credits spent: 0"]

S5 = ["$ ./demo/demo.sh          # phase 3 - prevent   grounding_mode: brief", ""]
S5 += wrap("Acme Pro is $35 per user per month. The API is on v3.0.0, which is current. "
           "Acme's CEO is Priya Raman. Under the EU AI Act, the maximum fine is 3% of global "
           "turnover.", 88)
S5 += ["", "grounded requests: 1      corrections needed: 0"]

S6 = ["$ ./demo/live.sh \"Claude Sonnet 5 costs $15 per million input tokens.",
      "                  Claude Sonnet 5 costs $2 per million input tokens.\"", "",
      "live Tavily  ·  real vendor pages", "",
      "  pricing  CONTRADICTED   Claude Sonnet 5 costs $15 per million input tokens."]
S6 += wrap('"Claude Sonnet 5 is available everywhere today at $2 per million input tokens '
           'and $10 per million output tokens."', 84)
S6 += ["    anthropic.com/news/claude-sonnet-5   authority 1.00", "",
       "  pricing  SUPPORTED      Claude Sonnet 5 costs $2 per million input tokens."]

SECTIONS = [
    ("s1", "terminal", S1),
    ("s2", "terminal", S2),
    ("s3", "images", ["report_v1.png", "report_v2.png", "report_v3.png"]),
    ("s4", "terminal", S4),
    ("s5", "terminal", S5),
    ("s6", "terminal", S6),
    ("s7", "card", None),
]

LEAD = 0.45   # silence before the voice starts
TAIL = 0.85   # breathing room after it ends


def build_segment(key, kind, payload, audio):
    dur = duration(audio) + LEAD + TAIL
    imgs = []
    if kind == "terminal":
        lines = payload
        # Reveal the transcript line by line, then hold. Keyframes only: the concat
        # demuxer holds each frame for its stated duration, so this stays cheap.
        reveal = min(dur * 0.62, max(2.0, len(lines) * 0.32))
        step = reveal / max(1, len(lines))
        for i in range(1, len(lines) + 1):
            p = os.path.join(FRAMES, f"{key}_{i:02d}.png")
            render_terminal(lines[:i], p)
            imgs.append((p, step))
        imgs[-1] = (imgs[-1][0], imgs[-1][1] + (dur - reveal))
    elif kind == "images":
        per = dur / len(payload)
        for i, src in enumerate(payload):
            p = os.path.join(FRAMES, f"{key}_{i:02d}.png")
            fit_image(os.path.join(HERE, src), p)
            imgs.append((p, per))
    else:
        p = os.path.join(FRAMES, f"{key}_00.png")
        render_card(p)
        imgs = [(p, dur)]

    lst = os.path.join(FRAMES, f"{key}.txt")
    with open(lst, "w") as fh:
        for p, d in imgs:
            fh.write(f"file '{p}'\nduration {d:.3f}\n")
        fh.write(f"file '{imgs[-1][0]}'\n")

    seg = os.path.join(SEGS, f"{key}.mp4")
    cmd = [FFMPEG, "-y", "-f", "concat", "-safe", "0", "-i", lst, "-i", audio,
           "-af", f"adelay={int(LEAD*1000)}|{int(LEAD*1000)},apad",
           "-t", f"{dur:.3f}",
           # The concat demuxer stops at the last keyframe; clone it so the picture holds
           # for the whole narration instead of ending seconds before the voice does.
           "-vf", f"fps=30,tpad=stop_mode=clone:stop_duration={dur + 1:.3f}",
           "-c:v", "libx264", "-preset", "medium", "-crf", "20",
           "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "160k",
           "-ar", "48000", "-ac", "2", "-movflags", "+faststart", seg]
    r = subprocess.run(cmd, capture_output=True, text=True)
    if r.returncode != 0:
        print(r.stderr[-1500:])
        sys.exit(f"ffmpeg failed on {key}")
    print(f"{key}: {duration(seg):.2f}s  ({len(imgs)} keyframes)")
    return seg


def main():
    segs = []
    for key, kind, payload in SECTIONS:
        audio = os.path.join(HERE, "vo", key + ".mp3")
        segs.append(build_segment(key, kind, payload, audio))

    lst = os.path.join(SEGS, "all.txt")
    with open(lst, "w") as fh:
        for s in segs:
            fh.write(f"file '{s}'\n")
    out = os.path.join(HERE, "freshgauge-demo.mp4")
    r = subprocess.run([FFMPEG, "-y", "-f", "concat", "-safe", "0", "-i", lst,
                        "-c", "copy", "-movflags", "+faststart", out],
                       capture_output=True, text=True)
    if r.returncode != 0:
        print(r.stderr[-1500:])
        sys.exit("concat failed")
    print("final:", out, f"{duration(out):.2f}s", os.path.getsize(out), "bytes")


if __name__ == "__main__":
    main()
