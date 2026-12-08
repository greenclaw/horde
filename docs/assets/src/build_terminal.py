#!/usr/bin/env python3
"""Build the README terminal: docs/assets/terminal-light.svg and docs/assets/terminal-dark.svg.

Usage (from the repository root):
  uv run --with fonttools --with brotli docs/assets/src/build_terminal.py --fonts DIR
DIR holds JetBrainsMono.ttf (variable font, SIL OFL 1.1, from google/fonts
ofl/jetbrainsmono; see docs/assets/NOTICE). The SVG embeds a woff2 subset as base64,
because an SVG shown through <img> cannot load web fonts.

The terminal replays one task with real horde output lines: each command types itself
with a cursor, a running state shows, then its output appears. CSS @keyframes only; under prefers-reduced-motion, and wherever CSS animation does not run,
the SVG shows the final frame. The canvas outside the window is transparent, so the
image sits on the GitHub page colour of either theme.
"""
import argparse, base64, io
from pathlib import Path
from xml.sax.saxutils import escape
from fontTools.ttLib import TTFont
from fontTools.varLib import instancer
from fontTools import subset

OUT = Path(__file__).resolve().parent.parent
CHARS = "".join(chr(c) for c in range(0x20, 0x7F))

THEMES = {  # the greenclaw profile palette (bg and grid unused: the canvas is transparent)
    "dark": dict(bg="#0A0E14", panel="#0F161F", line="#1F2B3A", text="#E8EEF5", mute="#93A1B2",
                 amber="#F4A63B", teal="#43D1BC", grid="#1B2634", glow=0.20),
    "light": dict(bg="#F5F0E6", panel="#FBF8F1", line="#D8CDB8", text="#121C26", mute="#55626F",
                  amber="#A85A00", teal="#0B7468", grid="#E3DAC8", glow=0.12),
}

# Rows of the scene. cmd: typed at the prompt (type = start, end of typing); its output rows follow.
# out rows: icon ("ok", "fail" or ""), colour class, text, t = second the row appears, run = second its
# "running" state starts (shown on the same line until t). note = narration between commands.
# Every out line is printed by horde (launch.go, hooks.go + ledger.go, gate_agent.go, ship_tasks.go,
# the ship command's DONE); paths shortened to the task directory.
ROWS = [
    dict(kind="cmd", text="horde launch .horde/tasks/FIX-1 --harness claude", type=(0.6, 2.1)),
    dict(kind="out", icon="ok", cls="out", text="launch: ok (claude on opus, effort medium)", run=2.3, t=3.6),
    dict(kind="note", text="# executor implements, then claims it is done", t=4.6),
    dict(kind="out", icon="fail", cls="bad", text="Stop refused: .horde/tasks/FIX-1/report.json is missing or invalid.", t=5.8),
    dict(kind="out", icon="", cls="bad", text='- done_when[1] "go test ./...": never ran in the recorded session', t=6.2),
    dict(kind="note", text="# executor runs go test ./..., claims again: accepted", t=7.4),
    dict(kind="cmd", text="horde gate .horde/tasks/FIX-1", type=(8.4, 9.6)),
    dict(kind="out", icon="ok", cls="out", text="gate: fix round 1 sent (1 findings)", run=9.8, t=11.8),
    dict(kind="note", text="# executor fixes the finding, claims again", t=12.8),
    dict(kind="cmd", text="horde gate .horde/tasks/FIX-1", type=(13.8, 15.0)),
    dict(kind="out", icon="ok", cls="good", text="gate: clean, ready for the lead's ship", run=15.2, t=17.2),
    dict(kind="cmd", text="horde ship .horde/tasks/FIX-1", type=(18.2, 19.4)),
    dict(kind="out", icon="", cls="out", text="pull request #42", run=19.6, t=21.0),
    dict(kind="out", icon="ok", cls="good", text="DONE", t=21.8),
    dict(kind="prompt", t=22.6),
]
LOOP = 30.0
FADE = (28.6, 29.4)        # the final frame holds from 22.6 s to here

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

W, H = 1200, 540
TX, TY, TW_, TH = 60, 40, 1080, 460        # terminal frame
X_ICON, X_TEXT = TX + 30, TX + 52
LINE, FS = 26, 15

KF = {}
def pct(t): return f"{t / LOOP * 100:.2f}%"

def window(t0, t1=None):
    """class visible from t0 to t1 (or the loop end), hidden otherwise."""
    key = (t0, t1)
    if key not in KF:
        fr = f"0%,{pct(t0)}{{opacity:0}}{pct(t0 + 0.05)}{{opacity:1}}"
        fr += f"{pct(t1)}{{opacity:1}}{pct(t1 + 0.05)},100%{{opacity:0}}" if t1 else "100%{opacity:1}"
        KF[key] = (f"w{len(KF)}", f"{{{fr}}}")
    return KF[key][0]

def txt(x, y, s, cls, extra=""):
    return f'<text class="t {cls}" x="{x:.1f}" y="{y}"{extra}>{escape(s)}</text>'

def icon(kind, x, y, c):
    m = y - 5
    if kind == "ok":
        return (f'<path d="M{x-5} {m}l3.5 3.5 6.5-7" fill="none" stroke="{c["teal"]}" stroke-width="1.8" '
                f'stroke-linecap="round" stroke-linejoin="round"/>')
    if kind == "fail":
        return (f'<path d="M{x-4} {m-4}l8 8M{x+4} {m-4}l-8 8" fill="none" stroke="{c["amber"]}" '
                f'stroke-width="1.8" stroke-linecap="round"/>')
    if kind == "run":
        return f'<circle cx="{x}" cy="{m}" r="4" fill="none" stroke="{c["mute"]}" stroke-width="1.5"/>'
    return ""

def terminal(theme):
    KF.clear()
    c = THEMES[theme]
    ch = tw("jb500", "a", FS)              # advance of one mono character
    rows, typing = [], []
    y = TY + 76
    for i, r in enumerate(ROWS):
        if r["kind"] == "cmd":
            t0, t1 = r["type"]
            assert X_TEXT + len(r["text"]) * ch < TX + TW_ - 30, r["text"]
            rows.append(f'<g class="{window(t0)}">{txt(X_ICON, y, "$", "pr")}{txt(X_TEXT, y, r["text"], "cmd")}</g>')
            # a cover in the panel colour and the cursor slide right one character per step: the command types itself
            n, wpx = len(r["text"]), len(r["text"]) * ch
            name = f"ty{i}"
            typing.append(f"@keyframes {name}{{0%,{pct(t0 - 0.02)}{{transform:translateX(0);opacity:0}}{pct(t0)}{{transform:translateX(0);opacity:1}}"
                          f"{pct(t1)}{{transform:translateX({wpx:.1f}px);opacity:1}}"
                          f"{pct(t1 + 0.15)},100%{{transform:translateX({wpx:.1f}px);opacity:0}}}}"
                          f".{name}{{animation:{name} {LOOP}s steps({n},end) infinite}}")
            rows.append(f'<g class="tr {name}"><rect x="{X_TEXT - 1:.1f}" y="{y - 17}" width="{wpx + 16:.1f}" height="24" '
                        f'fill="{c["panel"]}"/><rect x="{X_TEXT:.1f}" y="{y - 14}" width="{ch:.1f}" height="18" fill="{c["amber"]}"/></g>')
        elif r["kind"] == "prompt":
            rows.append(f'<g class="{window(r["t"])}">{txt(X_ICON, y, "$", "pr")}'
                        f'<rect x="{X_TEXT:.1f}" y="{y - 14}" width="{ch:.1f}" height="18" fill="{c["amber"]}"/></g>')
        else:
            assert X_TEXT + len(r["text"]) * ch < TX + TW_ - 30, r["text"]
            final = icon(r.get("icon", ""), X_ICON + 4, y, c) + txt(X_TEXT, y, r["text"], r.get("cls", "note"))
            if "run" in r:
                rows.append(f'<g class="tr {window(r["run"], r["t"])}">{icon("run", X_ICON + 4, y, c)}'
                            f'{txt(X_TEXT, y, "running", "out")}</g>')
            rows.append(f'<g class="{window(r["t"])}">{final}</g>')
        y += LINE
    assert y - LINE < TY + TH - 16
    anim = ("".join(f"@keyframes {n}{fr}.{n}{{animation:{n} {LOOP}s linear infinite}}" for n, fr in KF.values())
            + "".join(typing)
            + f".scene{{animation:fade {LOOP}s linear infinite}}"
            f"@keyframes fade{{0%,{pct(FADE[0])}{{opacity:1}}{pct(FADE[1])},100%{{opacity:0}}}}")
    css = (css_fonts()
           + f".t{{font-family:{JB};font-weight:500;font-size:{FS}px;white-space:pre}}"
           + f".cmd{{fill:{c['text']}}}.pr{{fill:{c['amber']}}}.out{{fill:{c['mute']}}}.note{{fill:{c['mute']};opacity:.75}}"
           + f".bad{{fill:{c['amber']}}}.good{{fill:{c['teal']}}}.ttl{{fill:{c['mute']}}}"
           + ".tr{opacity:0}"   # typing covers and running states: absent from the static final frame
           # static final frame by default; the loop runs only when the viewer has not asked for reduced motion
           + "@media (prefers-reduced-motion:no-preference){" + anim + "}")
    body = f'''<defs>
<radialGradient id="glow" cx="50%" cy="50%" r="50%"><stop offset="0" stop-color="{c['teal']}" stop-opacity="{c['glow']}"/><stop offset="1" stop-color="{c['teal']}" stop-opacity="0"/></radialGradient>
<radialGradient id="glow2" cx="50%" cy="50%" r="50%"><stop offset="0" stop-color="{c['amber']}" stop-opacity="{c['glow'] * 0.7:.3f}"/><stop offset="1" stop-color="{c['amber']}" stop-opacity="0"/></radialGradient>
</defs>
<ellipse cx="{W * 0.36:.0f}" cy="{H / 2:.0f}" rx="{W * 0.42:.0f}" ry="{H * 0.5:.0f}" fill="url(#glow)"/>
<ellipse cx="{W * 0.68:.0f}" cy="{H / 2 + 20:.0f}" rx="{W * 0.36:.0f}" ry="{H * 0.45:.0f}" fill="url(#glow2)"/>
<rect x="{TX}" y="{TY}" width="{TW_}" height="{TH}" rx="12" fill="{c['panel']}" stroke="{c['line']}" stroke-width="1.5"/>
<path d="M{TX} {TY + 40}H{TX + TW_}" stroke="{c['line']}" stroke-width="1.5"/>
<g fill="{c['line']}"><circle cx="{TX + 22}" cy="{TY + 20}" r="6"/><circle cx="{TX + 42}" cy="{TY + 20}" r="6"/><circle cx="{TX + 62}" cy="{TY + 20}" r="6"/></g>
<text class="t ttl" x="{TX + TW_ / 2}" y="{TY + 25}" text-anchor="middle">myapp: lead session, task FIX-1</text>
<g class="scene">{"".join(rows)}</g>'''
    title = "horde in a terminal: one task from launch to ship"
    desc = ("The lead launches an executor for task FIX-1; the stop hook refuses its first claim of done "
            "because go test never ran; horde gate sends one fix round, then reports clean; horde ship prints DONE.")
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
