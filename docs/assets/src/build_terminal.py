#!/usr/bin/env python3
"""Build the README terminal: docs/assets/terminal-light.svg and docs/assets/terminal-dark.svg.

Usage (from the repository root):
  uv run --with fonttools --with brotli docs/assets/src/build_terminal.py --fonts DIR
DIR holds JetBrainsMono.ttf (variable font, SIL OFL 1.1, from google/fonts
ofl/jetbrainsmono; see docs/assets/NOTICE). The SVG embeds a woff2 subset as base64,
because an SVG shown through <img> cannot load web fonts.

The terminal replays one task with real horde output lines: each command types itself
behind a cursor, a running state shows, then its output appears. CSS @keyframes only.
The static frame (prefers-reduced-motion, or no CSS animation) is the finished screen.
Palette and window style match the flow scene (build_flow.py) and the profile terminal.
"""
import argparse, base64, io
from pathlib import Path
from xml.sax.saxutils import escape
from fontTools.ttLib import TTFont
from fontTools.varLib import instancer
from fontTools import subset

OUT = Path(__file__).resolve().parent.parent
CHARS = "".join(chr(c) for c in range(0x20, 0x7F))

THEMES = {  # the greenclaw profile palette, backgrounds set to GitHub's (as in build_flow.py)
    "dark": dict(bg="#0d1117", line="#1F2B3A", sep="#1A2430", text="#E8EEF5", mute="#93A1B2",
                 amber="#F4A63B", teal="#43D1BC"),
    "light": dict(bg="#ffffff", line="#D8CDB8", sep="#EAE3D6", text="#121C26", mute="#55626F",
                  amber="#A85A00", teal="#0B7468"),
}

# Rows. cmd: (verb, args) typed at the prompt during type=(start, end). out: icon ok/fail/"",
# colour class, text, t = second it appears, run = second its running state starts.
# Every out line is printed by horde (launch.go, hooks.go, gate_agent.go,
# ship_tasks.go, the ship command's DONE); paths shortened to the task directory.
ROWS = [
    dict(kind="cmd", verb="horde launch", args=" .horde/tasks/FIX-1 --harness claude", type=(0.3, 0.95)),
    dict(kind="out", icon="ok", cls="out", text="launch: ok (claude on opus, effort medium)", run=1.05, t=1.7),
    dict(kind="note", text="# executor implements, then claims it is done", t=2.1),
    # one line of the hook, wrapped here
    dict(kind="out", icon="fail", cls="bad", text="Stop refused: nothing committed: head 5c1d9e0 has no commit beyond Base 5c1d9e0; commit your work", t=2.5),
    dict(kind="out", icon="", cls="bad", text="on the task branch and claim again (move scratch files to .horde/tasks/FIX-1 or delete them)", t=2.5),
    dict(kind="note", text="# executor commits its work, claims again: accepted", t=3.2),
    dict(kind="cmd", verb="horde gate", args=" .horde/tasks/FIX-1", type=(3.6, 4.15)),
    dict(kind="out", icon="", cls="out", text="gate: fix round 1 sent (1 findings)", run=4.25, t=4.95),
    dict(kind="note", text="# executor fixes the finding, claims again", t=5.4),
    dict(kind="cmd", verb="horde gate", args=" .horde/tasks/FIX-1", type=(5.8, 6.35)),
    dict(kind="out", icon="ok", cls="good", text="gate: clean, ready for the lead's ship", run=6.45, t=7.15),
    dict(kind="cmd", verb="horde ship", args=" .horde/tasks/FIX-1", type=(7.55, 8.1)),
    dict(kind="out", icon="", cls="out", text="pull request pr:#42", run=8.2, t=8.9),
    dict(kind="out", icon="ok", cls="good", text="DONE", t=9.3),
    dict(kind="prompt", t=9.7),
]
LOOP = 13.4
FADE = (12.4, 12.9)        # the final frame holds from 9.7 s to 12.4 s

FACES = {}

def load_fonts(d):
    d = Path(d)
    for key, fam, w, fn in [("jb500", "JetBrains Mono", 500, "JetBrainsMono.ttf")]:
        f = instancer.instantiateVariableFont(TTFont(d / fn), {"wght": w})
        missing = [c for c in CHARS if ord(c) not in f.getBestCmap()]
        if missing:
            raise SystemExit(f"{key}: glyphs missing {missing}")
        opts = subset.Options(); opts.flavor = "woff2"; opts.layout_features = ["kern", "liga", "calt"]
        opts.hinting = False; opts.name_IDs = [1, 2]; opts.notdef_outline = True
        b = io.BytesIO(); f.save(b)
        sub = TTFont(io.BytesIO(b.getvalue()))
        s = subset.Subsetter(opts); s.populate(text=CHARS); s.subset(sub)
        buf = io.BytesIO(); sub.flavor = "woff2"; sub.save(buf)
        FACES[key] = (fam, w, f, base64.b64encode(buf.getvalue()).decode())

def tw(key, text, size):
    f = FACES[key][2]; cmap = f.getBestCmap(); hm = f["hmtx"]
    return sum(hm[cmap[ord(c)]][0] for c in text) * size / f["head"].unitsPerEm

def css_fonts():
    return "".join(f'@font-face{{font-family:"{fam}";font-weight:{w};'
                   f'src:url(data:font/woff2;base64,{b64}) format("woff2")}}' for fam, w, _, b64 in FACES.values())

JB = "'JetBrains Mono',monospace"

W = 1200
FS, LINE = 17, 30
BAR = 40                   # title bar height
X_ICON, X_TEXT = 32, 58
Y0 = BAR + 34              # first baseline
H = Y0 + (len(ROWS) - 1) * LINE + 26

KF = {}
def pct(t): return f"{t / LOOP * 100:.2f}%"

def window(t0, t1=None):
    """class visible from t0 to t1 (or the loop end), hidden otherwise."""
    key = (t0, t1)
    if key not in KF:
        fr = f"0%,{pct(t0)}{{opacity:0}}{pct(t0 + 0.04)}{{opacity:1}}"
        fr += f"{pct(t1)}{{opacity:1}}{pct(t1 + 0.04)},100%{{opacity:0}}" if t1 else "100%{opacity:1}"
        KF[key] = (f"w{len(KF)}", f"{{{fr}}}")
    return KF[key][0]

def icon(kind, y, c):
    x, m = X_ICON + 6, y - 6
    if kind == "ok":
        return (f'<path d="M{x-5} {m}l3.5 3.5 6.5-7" fill="none" stroke="{c["teal"]}" stroke-width="2" '
                f'stroke-linecap="round" stroke-linejoin="round"/>')
    if kind == "fail":
        return (f'<path d="M{x-4.5} {m-4.5}l9 9M{x+4.5} {m-4.5}l-9 9" fill="none" stroke="{c["amber"]}" '
                f'stroke-width="2" stroke-linecap="round"/>')
    if kind == "run":
        return f'<circle cx="{x}" cy="{m}" r="5" fill="none" stroke="{c["mute"]}" stroke-width="1.6"/>'
    return ""

def t(x, y, s, cls):
    return f'<text class="t {cls}" x="{x:.1f}" y="{y}">{escape(s)}</text>'

def terminal(theme):
    KF.clear()
    c = THEMES[theme]
    ch = tw("jb500", "a", FS)
    rows, typing = [], []
    for i, r in enumerate(ROWS):
        y = Y0 + i * LINE
        if r["kind"] == "cmd":
            t0, t1 = r["type"]
            text = r["verb"] + r["args"]
            assert X_TEXT + len(text) * ch < W - 40, text
            rows.append(f'<g class="{window(t0)}">{t(X_ICON, y, "$", "pr")}'
                        f'<text class="t" x="{X_TEXT}" y="{y}"><tspan class="cmd">{escape(r["verb"])}</tspan>'
                        f'<tspan class="arg">{escape(r["args"])}</tspan></text></g>')
            n, wpx = len(text), len(text) * ch
            name = f"ty{i}"
            typing.append(f"@keyframes {name}{{0%,{pct(t0 - 0.02)}{{transform:translateX(0);opacity:0}}"
                          f"{pct(t0)}{{transform:translateX(0);opacity:1}}"
                          f"{pct(t1)}{{transform:translateX({wpx:.1f}px);opacity:1}}"
                          f"{pct(t1 + 0.1)},100%{{transform:translateX({wpx:.1f}px);opacity:0}}}}"
                          f".{name}{{animation:{name} {LOOP}s steps({n},end) infinite}}")
            rows.append(f'<g class="tr {name}"><rect x="{X_TEXT - 1:.1f}" y="{y - 19}" width="{wpx + 18:.1f}" height="26" '
                        f'fill="{c["bg"]}"/><rect x="{X_TEXT:.1f}" y="{y - 16}" width="{ch:.1f}" height="21" fill="{c["amber"]}"/></g>')
        elif r["kind"] == "prompt":
            rows.append(f'<g class="{window(r["t"])}">{t(X_ICON, y, "$", "pr")}'
                        f'<rect x="{X_TEXT:.1f}" y="{y - 16}" width="{ch:.1f}" height="21" fill="{c["amber"]}"/></g>')
        else:
            assert X_TEXT + len(r["text"]) * ch < W - 40, r["text"]
            final = icon(r.get("icon", ""), y, c) + t(X_TEXT, y, r["text"], r.get("cls", "note"))
            if "run" in r:
                rows.append(f'<g class="tr {window(r["run"], r["t"])}">{icon("run", y, c)}{t(X_TEXT, y, "running", "out")}</g>')
            rows.append(f'<g class="{window(r["t"])}">{final}</g>')
    anim = ("".join(f"@keyframes {n}{fr}.{n}{{animation:{n} {LOOP}s linear infinite}}" for n, fr in KF.values())
            + "".join(typing)
            + f".scene{{animation:fade {LOOP}s linear infinite}}"
            f"@keyframes fade{{0%,{pct(FADE[0])}{{opacity:1}}{pct(FADE[1])},100%{{opacity:0}}}}")
    css = (css_fonts()
           + f".t{{font-family:{JB};font-weight:500;font-size:{FS}px;white-space:pre}}"
           + f".cmd{{fill:{c['text']}}}.arg{{fill:{c['mute']}}}.pr{{fill:{c['teal']}}}.out{{fill:{c['mute']}}}"
           + f".note{{fill:{c['mute']};opacity:.7}}.bad{{fill:{c['amber']}}}.good{{fill:{c['teal']}}}"
           + f".ttl{{font-family:{JB};font-weight:500;font-size:14px;fill:{c['mute']}}}"
           + ".tr{opacity:0}"   # typing covers and running states: absent from the static final frame
           + "@media (prefers-reduced-motion:no-preference){" + anim + "}")
    body = (f'<rect x=".75" y=".75" width="{W - 1.5}" height="{H - 1.5}" rx="10" fill="{c["bg"]}" stroke="{c["line"]}" stroke-width="1.5"/>'
            f'<line x1="1.5" x2="{W - 1.5}" y1="{BAR}" y2="{BAR}" stroke="{c["sep"]}" stroke-width="1.5"/>'
            f'<rect x="{X_ICON}" y="16" width="8" height="8" fill="{c["amber"]}"/>'
            f'<text class="ttl" x="{X_ICON + 18}" y="25">lead session: myapp, task FIX-1</text>'
            f'<text class="ttl" x="{W - X_ICON}" y="25" text-anchor="end">zsh</text>'
            f'<g class="scene">{"".join(rows)}</g>')
    title = "Horde in a terminal: one task from launch to ship"
    desc = ("The lead launches an executor for task FIX-1; the stop hook refuses its first claim of done "
            "because nothing is committed; horde gate sends one fix round, then reports clean; horde ship prints DONE.")
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H}" width="{W}" height="{H}" role="img" '
            f'aria-labelledby="t d"><title id="t">{escape(title)}</title><desc id="d">{escape(desc)}</desc>'
            f'<style>{css}</style>{body}</svg>\n')

if __name__ == "__main__":
    ap = argparse.ArgumentParser(); ap.add_argument("--fonts", required=True); a = ap.parse_args()
    load_fonts(a.fonts)
    for th in THEMES:
        p = OUT / f"terminal-{th}.svg"
        p.write_text(terminal(th), encoding="utf-8")
        kb = p.stat().st_size / 1024
        assert kb < 300, f"{p.name} is {kb:.0f} KB"
        print(f"{p.name:20s}{kb:6.1f} KB")
