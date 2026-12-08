#!/usr/bin/env python3
"""Build the README scene: docs/assets/flow-light.svg and docs/assets/flow-dark.svg.

Usage (from the repository root):
  uv run --with fonttools --with brotli docs/assets/src/build_flow.py --fonts DIR
DIR holds JetBrainsMono.ttf (variable, SIL OFL 1.1; see docs/assets/NOTICE). The SVG
embeds a woff2 subset as base64, because an SVG shown through <img> cannot load web fonts.

An isometric pixel scene (drawn at half resolution and scaled x2, 2:1 iso grid, tile 16x8
units) of one horde task: the lead writes a brief, horde launch sends it to three executors
in their own worktrees, the stop hook refuses the first claim once, horde gate sends one fix
round back to the same executor, then turns clean, horde ship merges and removes the worktree.
Motion is CSS @keyframes only (one 12 s loop, a pause at the end). The static frame, shown
under prefers-reduced-motion and wherever CSS animation does not run, is the end state with
every stage visible. Look follows the greenclaw profile's pipes scene (its helpers below).
"""
import argparse, base64, io
from pathlib import Path
from xml.sax.saxutils import escape
from fontTools.ttLib import TTFont
from fontTools.varLib import instancer
from fontTools import subset

OUT = Path(__file__).resolve().parent.parent
W, H = 1200, 480          # px; scene units are px / 2
OX, OY = 190, 36          # scene origin of iso point (0, 0)
LOOP = 12.0

PAL = {  # the greenclaw profile palette, backgrounds set to GitHub's
    "dark": dict(bg="#0d1117", line="#1F2B3A", text="#E8EEF5", mute="#93A1B2", amber="#F4A63B",
                 teal="#43D1BC", grid="#1B2634"),
    "light": dict(bg="#ffffff", line="#D8CDB8", text="#121C26", mute="#55626F", amber="#A85A00",
                  teal="#0B7468", grid="#E3DAC8"),
}

def mix(a, b, t):
    rgb = lambda h: [int(h[i:i + 2], 16) for i in (1, 3, 5)]
    return "#" + "".join(f"{round(x + (y - x) * t):02x}" for x, y in zip(rgb(a), rgb(b)))

def theme(name):
    p = dict(PAL[name])
    if name == "dark":
        p.update(ol=mix(p["bg"], "#000000", .5), top=mix(p["line"], p["mute"], .42), left=mix(p["line"], p["mute"], .2),
                 right=mix(p["line"], p["bg"], .3), hi=mix(p["line"], p["mute"], .6), mid=mix(p["line"], p["mute"], .28),
                 lo=mix(p["line"], p["bg"], .4), dial=mix(p["mute"], p["text"], .55), dots=p["grid"],
                 shadow="#000000", shop=".45", steam=p["mute"], glass=mix(p["bg"], p["teal"], .18))
    else:
        w = p["bg"]
        p.update(ol=mix(p["text"], p["mute"], .25), top=mix(w, p["mute"], .08), left=mix(w, p["mute"], .26),
                 right=mix(w, p["mute"], .44), hi=mix(w, p["mute"], .04), mid=mix(w, p["mute"], .24),
                 lo=mix(w, p["mute"], .46), dial=w, dots=mix(w, p["mute"], .22),
                 shadow=p["mute"], shop=".2", steam=p["mute"], glass=mix(w, p["teal"], .12))
    return p

# ---------------------------------------------------------------- iso geometry (scene units)
def scr(i, j, z=0):
    return OX + 8 * (i - j), OY + 4 * (i + j) - z

def pts(*ps):
    return " ".join(f"{x:g},{y:g}" for x, y in ps)

def poly(ps, fill, c, extra=""):
    return f'<polygon points="{pts(*ps)}" fill="{fill}" stroke="{c["ol"]}"{extra}/>'

def box(c, i, j, z0, a, b, h, top=None, left=None, right=None):
    B, R, F, L = scr(i, j, z0 + h), scr(i + a, j, z0 + h), scr(i + a, j + b, z0 + h), scr(i, j + b, z0 + h)
    Fd, Rd, Ld = scr(i + a, j + b, z0), scr(i + a, j, z0), scr(i, j + b, z0)
    return (poly([L, F, Fd, Ld], left or c["left"], c) + poly([F, R, Rd, Fd], right or c["right"], c)
            + poly([B, R, F, L], top or c["top"], c))

def face_l(i, j, z0, a, b, u0, u1, v0, v1):
    """parallelogram on the +J (left, visible) face of box(i,j,z0,a,b): u along I, v up"""
    return [scr(i + u0, j + b, z0 + v0), scr(i + u1, j + b, z0 + v0), scr(i + u1, j + b, z0 + v1), scr(i + u0, j + b, z0 + v1)]

def face_r(i, j, z0, a, b, u0, u1, v0, v1):
    """parallelogram on the +I (right, visible) face: u from front corner toward -J"""
    return [scr(i + a, j + b - u0, z0 + v0), scr(i + a, j + b - u1, z0 + v0), scr(i + a, j + b - u1, z0 + v1), scr(i + a, j + b - u0, z0 + v1)]

def cyl(c, i, j, z0, r, h, gid, bands=()):
    x, y = scr(i, j, z0); t = y - h
    s = (f'<ellipse cx="{x}" cy="{y}" rx="{r}" ry="{r/2:g}" fill="url(#{gid})" stroke="{c["ol"]}"/>'
         f'<rect x="{x-r}" y="{t}" width="{2*r}" height="{h}" fill="url(#{gid})"/>'
         f'<path d="M{x-r} {t}V{y}M{x+r} {t}V{y}" stroke="{c["ol"]}"/>')
    for v in bands:
        s += f'<path d="M{x-r} {y-v}A{r} {r/2:g} 0 0 0 {x+r} {y-v}" fill="none" stroke="{c["ol"]}" opacity=".7"/>'
    return s + f'<ellipse cx="{x}" cy="{t}" rx="{r}" ry="{r/2:g}" fill="{c["top"]}" stroke="{c["ol"]}"/>'

PR = 3  # pipe radius

def pipe(c, path, flanges=True):
    """path: list of (i,j,z); segments are along I, J or vertical"""
    P = [scr(*p) for p in path]
    segs = list(zip(P, P[1:]))
    def band(d0, d1, col):
        out = ""
        for (x0, y0), (x1, y1) in segs:
            if x0 == x1:  # vertical riser
                out += f'<rect x="{x0+d0}" y="{min(y0,y1)}" width="{d1-d0}" height="{abs(y1-y0)}" fill="{col}"/>'
            else:
                out += f'<polygon points="{pts((x0,y0+d0),(x1,y1+d0),(x1,y1+d1),(x0,y0+d1))}" fill="{col}"/>'
        return out
    shadow = "".join(f'<polygon points="{pts(scr(a[0],a[1],0),scr(b[0],b[1],0),(scr(b[0],b[1],0)[0],scr(b[0],b[1],0)[1]+3),(scr(a[0],a[1],0)[0],scr(a[0],a[1],0)[1]+3))}"/>'
                     for a, b in zip(path, path[1:]) if a[2] == b[2])
    s = f'<g fill="{c["shadow"]}" opacity="{c["shop"]}">{shadow}</g>' if shadow else ""
    s += band(-PR - 1, PR + 1, c["ol"]) + band(-PR, PR, c["mid"]) + band(-PR, -PR + 1, c["hi"]) + band(PR - 1, PR, c["lo"])
    if flanges:
        for p in path[1:-1]:
            s += box(c, p[0] - .4, p[1] - .4, p[2] - PR - 1, .8, .8, 2 * PR + 2)
    return s


# ---------------------------------------------------------------- font
FONT = ""

def load_font(d, text):
    global FONT
    chars = "".join(sorted(set(text) | {" "}))
    f = instancer.instantiateVariableFont(TTFont(Path(d) / "JetBrainsMono.ttf"), {"wght": 500})
    missing = [ch for ch in chars if ord(ch) not in f.getBestCmap()]
    if missing:
        raise SystemExit(f"glyphs missing {missing}")
    o = subset.Options(); o.flavor = "woff2"; o.hinting = False; o.name_IDs = [1, 2]; o.notdef_outline = True
    b = io.BytesIO(); f.save(b); sub = TTFont(io.BytesIO(b.getvalue()))
    s = subset.Subsetter(o); s.populate(text=chars); s.subset(sub)
    buf = io.BytesIO(); sub.flavor = "woff2"; sub.save(buf)
    FONT = ('@font-face{font-family:"JetBrains Mono";font-weight:500;'
            f'src:url(data:font/woff2;base64,{base64.b64encode(buf.getvalue()).decode()}) format("woff2")}}')

# ---------------------------------------------------------------- timeline
KF = {}
def pct(t): return f"{t / LOOP * 100:.2f}%"

def window(t0, t1=None):
    """animation class: visible from t0 to t1 (or the loop's fade-out), hidden otherwise."""
    key = (t0, t1)
    if key not in KF:
        end = t1 if t1 is not None else 11.4
        fr = "0%{opacity:1}" if t0 == 0 else f"0%,{pct(t0)}{{opacity:0}}{pct(t0 + .15)}{{opacity:1}}"
        fr += f"{pct(end)}{{opacity:1}}{pct(end + .15)},100%{{opacity:0}}"
        KF[key] = (f"w{len(KF)}", fr)
    return KF[key][0]

Z = 8                        # pipe centre height
LINES = [0, 5, 10]           # executor lines (j); the story runs on the middle one
SJ = 5
EX = 11                      # executor boxes: i = EX .. EX + 4
VALVE, GATE, OUTLET = 21, 26, 35
# story crate: (time s, i, opacity). It moves along I on line SJ, except the launch.
STORY = [(0, 3, 0), (.9, 3, 0), (1.0, 3, 1), (2.3, 13, 1), (3.4, 13, 1), (4.0, 19.5, 1), (4.4, 19.5, 1),
         (5.0, 13, 1), (5.6, 13, 1), (6.2, 19.5, 1), (6.8, 28, 1), (7.4, 28, 1), (8.2, 13, 1), (8.6, 13, 1),
         (9.4, 28, 1), (9.6, 28, 1), (10.2, 34, 1), (11.4, 34, 1), (11.6, 34, 0), (12, 34, 0)]
# the other two executors' crates: launch, then they stay at work inside their boxes
SIDE = [(0, 3, SJ, 0), (.9, 3, SJ, 0), (1.0, 3, SJ, 1), (1.5, 7, SJ, 1), (1.9, 7, None, 1), (2.5, 13, None, 1),
        (11.4, 13, None, 1), (11.6, 13, None, 0), (12, 13, None, 0)]

def d(i, j):  # screen offset of iso point (i, j) from (0, 0), scene units
    return 8 * (i - j), 4 * (i + j)

def crate_css(name, frames, final):
    ks = "".join(f"{pct(t)}{{transform:translate({x:g}px,{y:g}px);opacity:{o}}}" for t, x, y, o in frames)
    fx, fy = final
    return (f".{name}{{transform:translate({fx:g}px,{fy:g}px)}}"
            f"@keyframes {name}{{{ks}}}", f".{name}{{animation:{name} {LOOP}s linear infinite}}")

# ---------------------------------------------------------------- scene
def scene(c):
    g, anim, base = [], [], []
    defs = (f'<pattern id="dots" width="16" height="8" patternUnits="userSpaceOnUse"><rect width="1" height="1" fill="{c["dots"]}"/>'
            f'<rect x="8" y="4" width="1" height="1" fill="{c["dots"]}"/></pattern>'
            '<radialGradient id="fadeG" cx=".5" cy=".55" r=".6"><stop offset=".55" stop-color="#fff"/><stop offset="1" stop-color="#fff" stop-opacity="0"/></radialGradient>'
            f'<mask id="fade"><rect width="{W/2}" height="{H/2}" fill="url(#fadeG)"/></mask>'
            f'<linearGradient id="cg"><stop offset=".3" stop-color="{c["hi"]}"/><stop offset=".3" stop-color="{c["mid"]}"/>'
            f'<stop offset=".75" stop-color="{c["mid"]}"/><stop offset=".75" stop-color="{c["lo"]}"/></linearGradient>')
    g.append(f'<rect width="{W/2}" height="{H/2}" fill="url(#dots)" mask="url(#fade)"/>')
    # pipes: lead -> manifold, manifold across the lines, executor lines, story line to the outlet
    g.append(pipe(c, [(3, SJ, Z), (7, SJ, Z)], flanges=False))
    g.append(pipe(c, [(7, LINES[0], Z), (7, LINES[-1], Z)], flanges=False))
    for jj in LINES:
        g.append(pipe(c, [(7, jj, Z), (EX + 6 if jj != SJ else OUTLET, jj, Z)], flanges=False))
        if jj != SJ:
            g.append(box(c, EX + 6, jj - .5, Z - PR - 2, .6, 1, 2 * PR + 4))      # end cap: own branch, not merged here
    g.append(box(c, 6.4, LINES[0] - .6, Z - PR - 2, 1.2, LINES[-1] - LINES[0] + 1.2, 2 * PR + 4))   # manifold
    # lead desk with the brief
    g.append(box(c, 0, SJ - 1.5, 0, 3, 3, 16))
    g.append(poly(face_l(0, SJ - 1.5, 0, 3, 3, .4, 2.6, 6, 12), c["lo"], c))
    brief = box(c, .9, SJ - .7, 16, 1.4, 1.2, 1.5, top=c["text"], left=c["mute"], right=c["mute"])
    g.append(f'<g class="{window(.2)}">{brief}</g>')
    # crates (drawn before the boxes, so a crate inside a box is hidden)
    crate = box(c, -.7, -.7, Z - 4, 1.4, 1.4, 8, top=c["amber"], left=mix(c["amber"], c["ol"], .35), right=mix(c["amber"], c["ol"], .55))
    x0, y0 = d(0, SJ)
    fr = [(t, *d(i, SJ), o) for t, i, o in STORY]
    b, a = crate_css("cs", [(t, x - x0, y - y0, o) for t, x, y, o in fr], (d(34, SJ)[0] - x0, d(34, SJ)[1] - y0))
    base.append(b); anim.append(a)
    g.append(f'<g transform="translate({x0} {y0})"><g class="cs">{crate}</g></g>')
    for k, jj in enumerate(j for j in LINES if j != SJ):
        fr = [(t, *d(i, jj if j is None else j), o) for t, i, j, o in SIDE]
        name = f"cx{k}"
        b, a = crate_css(name, [(t, x - x0, y - y0, o) for t, x, y, o in fr], (d(13, jj)[0] - x0, d(13, jj)[1] - y0))
        base.append(b); anim.append(a)
        g.append(f'<g transform="translate({x0} {y0})"><g class="{name}">{crate}</g></g>')
    # executors, each with its own worktree tank on top; the lamp breathes while it works
    for jj in LINES:
        g.append(box(c, EX, jj - 1.1, 0, 3.6, 2.2, 18))
        g.append(poly(face_l(EX, jj - 1.1, 0, 3.6, 2.2, .5, 3.1, 5, 13), c["lo"], c))
        lamp = poly(face_l(EX, jj - 1.1, 0, 3.6, 2.2, .8, 1.3, 9, 11), c["teal"], c)
        g.append(f'<g class="lamp">{lamp}</g>')
        tank = cyl(c, EX + 1.8, jj, 18, 6, 10, "cg", bands=(4,))
        g.append(f'<g class="{"wt" if jj == SJ else ""}">{tank}</g>')
    # stop hook valve: open (teal) by default, closed amber while it refuses
    vx, vy = scr(VALVE, SJ, Z)
    g.append(box(c, VALVE - .9, SJ - .9, Z - PR - 3, 1.8, 1.8, 2 * PR + 6))
    g.append(f'<rect x="{vx-1.5}" y="{vy-22}" width="3" height="12" fill="{c["mid"]}" stroke="{c["ol"]}"/>')
    wheel = lambda col: (f'<ellipse cx="{vx}" cy="{vy-22}" rx="9" ry="4.5" fill="none" stroke="{c["ol"]}" stroke-width="3"/>'
                         f'<ellipse cx="{vx}" cy="{vy-22}" rx="9" ry="4.5" fill="none" stroke="{col}" stroke-width="1.5"/>'
                         f'<rect x="{vx-1.5}" y="{vy-23.5}" width="3" height="3" fill="{col}"/>')
    g.append(wheel(c["teal"]))
    g.append(f'<g class="tr {window(4.0, 6.05)}">{wheel(c["amber"])}</g>')
    # gate: a box with two gauges (risk list, reviewers) and a lamp
    G = (GATE, SJ - 1.6, 0, 4, 3.2, 20)
    g.append(box(c, *G))
    g.append(poly(face_l(*G[:5], .5, 3.5, 5, 15), c["lo"], c))
    gl = lambda col: poly(face_l(*G[:5], .9, 3.1, 8, 12), col, c)
    g.append(gl(c["teal"]))
    g.append(f'<g class="tr {window(0, 7.4)}">{gl(c["mid"])}</g>')
    g.append(f'<g class="tr {window(7.4, 9.4)}">{gl(c["amber"])}</g>')
    for k, ii in enumerate((GATE + 1.2, GATE + 2.8)):
        x, y = scr(ii, SJ, 20)
        g.append(f'<rect x="{x-1}" y="{y-10}" width="2" height="8" fill="{c["ol"]}"/>'
                 f'<circle cx="{x}" cy="{y-13}" r="5" fill="{c["dial"]}" stroke="{c["ol"]}"/>'
                 f'<g transform="translate({x} {y-13})"><g class="nd{k}"><rect x="-.5" y="-4" width="1" height="4" fill="{c["ol"]}"/></g></g>')
    # ship outlet
    g.append(box(c, OUTLET, SJ - 1.4, 0, 2.6, 2.8, 14, top=c["teal"]))
    g.append(poly(face_l(OUTLET, SJ - 1.4, 0, 2.6, 2.8, .4, 2.2, 4, 10), c["lo"], c))
    css_anim = ("".join(f"@keyframes {n}{{{fr}}}.{n}{{animation:{n} {LOOP}s linear infinite}}" for n, fr in KF.values())
                + "".join(anim)
                + ".lamp{animation:lamp 2.4s ease-in-out infinite}@keyframes lamp{0%,100%{opacity:.45}50%{opacity:1}}"
                + f".wt{{animation:wt {LOOP}s linear infinite}}@keyframes wt{{0%,{pct(10.2)}{{opacity:1}}{pct(10.6)},{pct(11.4)}{{opacity:.15}}{pct(11.6)},100%{{opacity:1}}}}"
                + "".join(f".nd{k}{{animation:nd{k} {LOOP}s ease-in-out infinite}}"
                          f"@keyframes nd{k}{{0%,{pct(6.8)}{{transform:rotate(-50deg)}}{pct(7.2)}{{transform:rotate({35 - 20 * k}deg)}}"
                          f"{pct(7.4)}{{transform:rotate({50 if k else 10}deg)}}{pct(9.0)}{{transform:rotate(-30deg)}}"
                          f"{pct(9.4)}{{transform:rotate(-50deg)}}100%{{transform:rotate(-50deg)}}}}" for k in range(2)))
    css_base = "".join(base) + ".tr{opacity:0}.wt{opacity:.15}.nd0,.nd1{transform:rotate(-50deg)}"
    return defs, "".join(g), css_base, css_anim

# ---------------------------------------------------------------- labels (px)
def px(i, j, z=0):
    x, y = scr(i, j, z); return 2 * x, 2 * y

def lab(x, y, name, tag, c, anchor="start", cls=""):
    k = f' class="{cls}"' if cls else ""
    s = f'<g{k}><text x="{x:g}" y="{y:g}" text-anchor="{anchor}" class="n">{escape(name)}</text>'
    if tag:
        s += f'<text x="{x:g}" y="{y + 17:g}" text-anchor="{anchor}" class="g">{escape(tag)}</text>'
    return s + "</g>"

def labels(c):
    s = []
    x, y = px(0, SJ + 1.5, 16); s.append(lab(x - 24, y - 10, "lead", "writes brief.md", c, "end"))
    x, y = px(7, LINES[-1] + .6, Z); s.append(lab(x - 30, y + 36, "horde launch", "one brief, one executor each", c, "end"))
    x, y = px(EX + 3.6, LINES[0] - 1.1, 28); s.append(lab(x + 24, y - 6, "executors", "own worktree each", c))
    x, y = px(VALVE - .9, SJ + .9, 0); s.append(lab(x - 14, y + 30, "stop hook", "checks ran after the last change?", c, "end"))
    s.append(f'<g class="tr {window(4.0, 6.05)}"><text x="{x - 14:g}" y="{y + 70:g}" text-anchor="end" class="w">'
             'Stop refused: report.json is missing or invalid</text></g>')
    x, y = px(GATE + 4, SJ - 1.6, 30); s.append(lab(x + 18, y - 4, "horde gate", "risk list, reviewers", c))
    s.append(f'<g class="tr {window(7.4, 9.4)}"><text x="{x + 18:g}" y="{y + 38:g}" class="w">'
             'fix round 1 -&gt; same executor</text></g>')
    s.append(f'<g class="{window(9.4)}"><text x="{x + 18:g}" y="{y + 38:g}" class="ok">gate: clean</text></g>')
    x, y = px(OUTLET + 2.6, SJ - 1.4, 14); s.append(lab(x + 20, y + 14, "horde ship", "PR merged, worktree removed", c, "start", window(10.2)))
    css = (f'.n{{font:500 17px "JetBrains Mono",monospace;fill:{c["text"]}}}'
           f'.g{{font:500 12px "JetBrains Mono",monospace;fill:{c["mute"]}}}'
           f'.w{{font:500 13px "JetBrains Mono",monospace;fill:{c["amber"]}}}'
           f'.ok{{font:500 13px "JetBrains Mono",monospace;fill:{c["teal"]}}}')
    return "".join(s), css

TEXT = ("lead writes brief.md horde launch one brief, one executor each executors own worktree each stop hook "
        "checks ran after the last change? Stop refused: report.json is missing or invalid horde gate risk list, reviewers "
        "fix round 1 -> same executor gate: clean horde ship PR merged, worktree removed")

def build(name):
    KF.clear()
    c = theme(name)
    defs, sc, css_base, _ = scene(c)
    labs, lcss = labels(c)
    _, _, _, css_anim = scene(c)        # second pass: KF now holds the label windows too
    css = (FONT + lcss + css_base
           # static end frame by default; the loop runs only when the viewer has not asked for reduced motion
           + "@media (prefers-reduced-motion:no-preference){" + css_anim + "}")
    desc = ("One horde task as a pipe scene: the lead writes a brief; horde launch sends work to three executors, "
            "each in its own worktree; the story crate reaches the stop hook, which closes once because the report "
            "is missing, goes back, reruns and passes; horde gate's reviewers send one fix round back to the same "
            "executor, then the gate turns clean; horde ship merges the pull request and removes the worktree.")
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H}" width="{W}" height="{H}" role="img" aria-labelledby="t d">'
            f'<title id="t">How a horde task flows from brief to ship</title><desc id="d">{escape(desc)}</desc>'
            f'<style>{css}</style><defs>{defs}</defs><rect width="{W}" height="{H}" fill="{c["bg"]}"/>'
            f'<g transform="scale(2)" shape-rendering="crispEdges" stroke-width="1">{sc}</g>{labs}</svg>\n')

if __name__ == "__main__":
    ap = argparse.ArgumentParser(); ap.add_argument("--fonts", required=True); a = ap.parse_args()
    load_font(a.fonts, TEXT)
    for th in ("dark", "light"):
        p = OUT / f"flow-{th}.svg"; p.write_text(build(th), encoding="utf-8")
        kb = p.stat().st_size / 1024
        assert kb < 300, f"{p.name} is {kb:.0f} KB"
        assert "http://" not in p.read_text().replace("http://www.w3.org/2000/svg", ""), "external URL"
        print(f"{p.name:14s}{kb:6.1f} KB")
