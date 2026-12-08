#!/usr/bin/env python3
"""Build the README terminal: docs/assets/terminal-light.svg and docs/assets/terminal-dark.svg.

Usage (from the repository root):
  uv run --with fonttools --with brotli docs/assets/src/build_terminal.py --fonts DIR
DIR holds JetBrainsMono.ttf (variable font, SIL OFL 1.1, from google/fonts
ofl/jetbrainsmono; see docs/assets/NOTICE). The SVG embeds a woff2 subset as base64,
because an SVG shown through <img> cannot load web fonts.

The terminal replays one task with real horde output lines. Its CSS @keyframes are the
only animation; under prefers-reduced-motion, and wherever CSS animation does not run,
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

# (kind, text): cmd = the lead's command, out = horde output, bad / good = a refusal / a pass,
# note = what happens between commands. Every out/bad/good line is printed by horde
# (launch.go, hooks.go + ledger.go, gate_agent.go, ship_tasks.go, the ship command's DONE);
# paths shortened to the task directory.
SCRIPT = [
    ("cmd", "horde launch .horde/tasks/FIX-1 --harness claude"),
    ("out", "launch: ok (claude on opus, effort medium)"),
    ("note", "# executor implements, then claims it is done"),
    ("bad", "Stop refused: .horde/tasks/FIX-1/report.json is missing or invalid."),
    ("bad", '- done_when[1] "go test ./...": never ran in the recorded session'),
    ("note", "# executor runs go test ./..., claims again: accepted"),
    ("cmd", "horde gate .horde/tasks/FIX-1"),
    ("out", "gate: fix round 1 sent (1 findings)"),
    ("note", "# executor fixes the finding, claims again"),
    ("cmd", "horde gate .horde/tasks/FIX-1"),
    ("good", "gate: clean, ready for the lead's ship"),
    ("cmd", "horde ship .horde/tasks/FIX-1"),
    ("out", "pull request #42"),
    ("good", "DONE"),
]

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
LINE, FS = 26, 15
CYCLE = 24.0                               # seconds per loop
SHOW_AT = [0.5, 1.6, 3.0, 4.6, 5.2, 7.0, 8.6, 9.8, 11.2, 12.8, 14.0, 15.6, 16.8, 17.8]
HOLD_END = 0.955                           # last frame holds until here, then fades out

def terminal(theme):
    c = THEMES[theme]
    assert len(SHOW_AT) == len(SCRIPT)
    for _, t in SCRIPT:
        assert tw("jb500", "$ " + t, FS) < TW_ - 64, t
    css = [css_fonts(),
           f".t{{font-family:{JB};font-weight:500;font-size:{FS}px;white-space:pre}}",
           f".cmd{{fill:{c['text']}}}.pr{{fill:{c['amber']}}}.out{{fill:{c['mute']}}}.note{{fill:{c['mute']};opacity:.75}}",
           f".bad{{fill:{c['amber']}}}.good{{fill:{c['teal']}}}"]
    lines, anim = [], []
    y0 = TY + 76
    for i, ((kind, text), at) in enumerate(zip(SCRIPT, SHOW_AT)):
        p = at / CYCLE * 100
        anim.append(f"@keyframes l{i}{{0%,{p:.2f}%{{opacity:0}}{p + 1.2:.2f}%,{HOLD_END * 100:.1f}%{{opacity:1}}100%{{opacity:0}}}}"
                    f".l{i}{{animation:l{i} {CYCLE}s linear infinite both}}")
        if kind == "cmd":
            body = f'<tspan class="pr">$ </tspan><tspan class="cmd">{escape(text)}</tspan>'
        else:
            body = f'<tspan class="{kind}">{escape(text)}</tspan>'
        lines.append(f'<text class="t l{i}" x="{TX + 32}" y="{y0 + i * LINE}">{body}</text>')
    # static final frame by default; the loop runs only when the viewer has not asked for reduced motion
    css.append("@media (prefers-reduced-motion:no-preference){" + "".join(anim) + "}")
    body = f'''<defs>
<radialGradient id="glow" cx="50%" cy="50%" r="50%"><stop offset="0" stop-color="{c['teal']}" stop-opacity="{c['glow']}"/><stop offset="1" stop-color="{c['teal']}" stop-opacity="0"/></radialGradient>
<radialGradient id="glow2" cx="50%" cy="50%" r="50%"><stop offset="0" stop-color="{c['amber']}" stop-opacity="{c['glow'] * 0.7:.3f}"/><stop offset="1" stop-color="{c['amber']}" stop-opacity="0"/></radialGradient>
</defs>
<ellipse cx="{W * 0.36:.0f}" cy="{H / 2:.0f}" rx="{W * 0.42:.0f}" ry="{H * 0.5:.0f}" fill="url(#glow)"/>
<ellipse cx="{W * 0.68:.0f}" cy="{H / 2 + 20:.0f}" rx="{W * 0.36:.0f}" ry="{H * 0.45:.0f}" fill="url(#glow2)"/>
<rect x="{TX}" y="{TY}" width="{TW_}" height="{TH}" rx="12" fill="{c['panel']}" stroke="{c['line']}" stroke-width="1.5"/>
<path d="M{TX} {TY + 40}H{TX + TW_}" stroke="{c['line']}" stroke-width="1.5"/>
<g fill="{c['line']}"><circle cx="{TX + 22}" cy="{TY + 20}" r="6"/><circle cx="{TX + 42}" cy="{TY + 20}" r="6"/><circle cx="{TX + 62}" cy="{TY + 20}" r="6"/></g>
<text class="t" x="{TX + TW_ / 2}" y="{TY + 25}" text-anchor="middle" fill="{c['mute']}">myapp: lead session, task FIX-1</text>
{"".join(lines)}'''
    title = "horde in a terminal: one task from launch to ship"
    desc = ("The lead launches an executor for task FIX-1; the stop hook refuses its first claim of done "
            "because go test never ran; horde gate sends one fix round, then reports clean; horde ship prints DONE.")
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H}" width="{W}" height="{H}" role="img" '
            f'aria-labelledby="t d"><title id="t">{escape(title)}</title><desc id="d">{escape(desc)}</desc>'
            f'<style>{"".join(css)}</style>{body}</svg>\n')

if __name__ == "__main__":
    ap = argparse.ArgumentParser(); ap.add_argument("--fonts", required=True); a = ap.parse_args()
    load_fonts(a.fonts)
    for th in THEMES:
        p = OUT / f"terminal-{th}.svg"
        p.write_text(terminal(th), encoding="utf-8")
        kb = p.stat().st_size / 1024
        assert kb < 300, f"{p.name} is {kb:.0f} KB"
        print(f"{p.name:20s}{kb:6.1f} KB")
