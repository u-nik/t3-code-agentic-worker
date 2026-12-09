#!/usr/bin/env python3
"""Draws the t3aw logo, the README banner and the diagrams in docs/assets.

Standard library only. Run it from anywhere after changing a drawing:

    python3 docs/assets/generate.py

The SVGs are self-contained (no <style>, no scripts, no external fonts) so
GitHub renders them in <img> tags. Every graphic sits on its own dark panel,
which reads the same in GitHub's light and dark themes.
"""

import html
import os
import struct
import zlib

OUT = os.path.dirname(os.path.abspath(__file__))

FONT = "ui-monospace, SFMono-Regular, Menlo, Consolas, 'Liberation Mono', monospace"

# Palette: one dark ground, light text, one hue per actor and status.
INK = "#0b0d16"  # pixel shadows
BG = "#141726"  # panel
DOT = "#232842"  # background dot grid
BOX = "#1c2135"  # box fill
EDGE = "#3d4566"  # neutral box stroke
TEXT = "#eef1f7"
MUTED = "#a3abc2"
AMBER = "#ffb52e"  # t3aw
CYAN = "#7ef3ff"  # agent, T3 Code
BLUE = "#7aa7ff"  # ready
VIOLET = "#c9a8ff"  # question
GREEN = "#8fe388"  # review
RED = "#ff7a8a"  # failed

# --------------------------------------------------------------------------
# Logo: a 32x32 robot worker with a hard hat and a headlamp.
# Each row is the left half; the right half is mirrored, with highlights
# swapped for shadows so the light falls from the top left.
# --------------------------------------------------------------------------

LOGO_COLORS = {
    "K": "#141625",  # outline
    "Y": "#ffb52e",  # hard hat
    "y": "#ffd978",  # hat highlight
    "o": "#e0861d",  # hat shadow
    "r": "#ffd978",  # hat ridge
    "b": "#b8661a",  # brim
    "P": "#f4fbff",  # lamp and eye glint
    "L": "#7ef3ff",  # lamp
    "l": "#2fc6dd",  # lamp shade
    "M": "#a8bacf",  # metal
    "W": "#dbe5ef",  # metal highlight
    "m": "#7a8ca6",  # metal shadow
    "n": "#5d6c86",  # deep metal shadow
    "V": "#1e2747",  # visor
    "w": "#34477a",  # visor glint
    "E": "#7ef3ff",  # eye
    "e": "#2fc6dd",  # eye glow
    "G": "#3a4566",  # speaker grille
    "R": "#ff5d73",  # ear light
}

LOGO_LEFT = [
    "................",
    "................",
    "...........KKKKK",
    ".........KKyyYYr",
    "........KyyYYYYr",
    ".......KyYYYYYYr",
    "......KyYYYYYYYr",
    ".....KyYYYYYYYKK",
    "....KyYYYYYYYKPL",
    "....KyYYYYYYYKLL",
    "...KyYYYYYYYYYKK",
    "..KyYYYYYYYYYYYY",
    ".Kbbbbbbbbbbbbbb",
    ".KKKKKKKKKKKKKKK",
    "...Knnnnnnnnnnnn",
    "...KWMMMMMMMMMMM",
    "...KWMKKKKKKKKKK",
    ".KKKWMKVVVVVVVVV",
    "KnnKWMKVVVEEVVVV",
    "KRnKWMKVVEEEEVVV",
    "KRnKWMKVVEEEEVVV",
    "KnnKWMKVVVeeVVVV",
    ".KKKWMKVVVVVVVVV",
    "...KWMKKKKKKKKKK",
    "...KWMMMMMMMMMMM",
    "...KWMMMMMKKKKKK",
    "...KWMMMMMKGKGKG",
    "...KWMMMMMKKKKKK",
    "...Knnnnnnnnnnnn",
    "....KKKKKKKKKKKK",
    "................",
    "................",
]

MIRROR = {"y": "o", "o": "y", "W": "m", "m": "W", "P": "l", "l": "P"}


def logo_grid():
    rows = []
    for half in LOGO_LEFT:
        assert len(half) == 16, half
        rows.append(list(half + "".join(MIRROR.get(c, c) for c in reversed(half))))
    assert len(rows) == 32
    # Glints that do not mirror: both eyes catch the light on the same side.
    rows[19][10] = "P"
    rows[19][20] = "P"
    rows[17][8] = "w"
    rows[18][8] = "w"
    return rows


def grid_rects(grid, colors, x=0, y=0, scale=1):
    """SVG rects for a pixel grid, one per horizontal run of one color."""
    out = []
    for r, row in enumerate(grid):
        c = 0
        while c < len(row):
            ch = row[c]
            if ch == ".":
                c += 1
                continue
            start = c
            while c < len(row) and row[c] == ch:
                c += 1
            out.append(
                f'<rect x="{fmt(x + start * scale)}" y="{fmt(y + r * scale)}" '
                f'width="{fmt((c - start) * scale)}" height="{fmt(scale)}" fill="{colors[ch]}"/>'
            )
    return out


def fmt(v):
    return f"{v:g}" if isinstance(v, float) else str(v)


# 5x7 pixel glyphs for the wordmark.
GLYPHS = {
    "t": [".#...", ".#...", "####.", ".#...", ".#...", ".#..#", "..##."],
    "3": ["####.", "....#", "....#", ".###.", "....#", "....#", "####."],
    "a": [".....", ".....", ".###.", "....#", ".####", "#...#", ".####"],
    "w": [".....", ".....", "#...#", "#...#", "#.#.#", "#.#.#", ".#.#."],
}


def wordmark(x, y, unit, colors, shadow=None):
    """The pixel wordmark "t3aw"; colors maps each letter to its fill."""
    out = []
    for layer in ("shadow", "face"):
        if layer == "shadow" and not shadow:
            continue
        cx = x
        for ch in "t3aw":
            grid = [row.replace("#", "S" if layer == "shadow" else "F") for row in GLYPHS[ch]]
            off = unit / 2 if layer == "shadow" else 0
            fill = shadow if layer == "shadow" else colors[ch]
            out += grid_rects(grid, {"S": fill, "F": fill}, cx + off, y + off, unit)
            cx += 6 * unit
    return out


# --------------------------------------------------------------------------
# Drawing helpers for the diagrams.
# --------------------------------------------------------------------------


def esc(s):
    return html.escape(s, quote=True)


def notched(x, y, w, h, s=4):
    """Path of a rectangle with two-step pixel corners."""
    return (
        f"M{x + 2 * s},{y}H{x + w - 2 * s}V{y + s}H{x + w - s}V{y + 2 * s}H{x + w}"
        f"V{y + h - 2 * s}H{x + w - s}V{y + h - s}H{x + w - 2 * s}V{y + h}"
        f"H{x + 2 * s}V{y + h - s}H{x + s}V{y + h - 2 * s}H{x}V{y + 2 * s}"
        f"H{x + s}V{y + s}H{x + 2 * s}Z"
    )


def box(x, y, w, h, stroke=EDGE, fill=BOX, shadow=True, dash=None, sw=2):
    out = []
    if shadow:
        out.append(f'<path d="{notched(x + 4, y + 4, w, h)}" fill="{INK}"/>')
    d = f' stroke-dasharray="{dash}"' if dash else ""
    out.append(f'<path d="{notched(x, y, w, h)}" fill="{fill}" stroke="{stroke}" stroke-width="{sw}"{d}/>')
    return out


def text(x, y, s, size=13, fill=TEXT, bold=False, anchor="start", spacing=None):
    attrs = f'x="{x}" y="{y}" font-size="{size}" fill="{fill}"'
    if bold:
        attrs += ' font-weight="700"'
    if anchor != "start":
        attrs += f' text-anchor="{anchor}"'
    if spacing:
        attrs += f' letter-spacing="{spacing}"'
    return [f"<text {attrs}>{esc(s)}</text>"]


def width(s, size):
    """Upper estimate of a monospace string's width."""
    return len(s) * 0.6 * size


def arrow(points, color, dashed=False, head=True):
    """An orthogonal polyline with a stepped pixel arrowhead at its end."""
    pts = " ".join(f"{x},{y}" for x, y in points)
    d = ' stroke-dasharray="6 5"' if dashed else ""
    out = [f'<polyline points="{pts}" fill="none" stroke="{color}" stroke-width="2"{d}/>']
    if head:
        (x0, y0), (x1, y1) = points[-2], points[-1]
        angle = {(1, 0): 0, (0, 1): 90, (-1, 0): 180, (0, -1): 270}[
            ((x1 > x0) - (x1 < x0), (y1 > y0) - (y1 < y0))
        ]
        x, y = x1, y1
        head_path = (
            f"M{x},{y - 1}H{x - 4}V{y - 3}H{x - 8}V{y - 5}H{x - 12}"
            f"V{y + 5}H{x - 8}V{y + 3}H{x - 4}V{y + 1}H{x}Z"
        )
        rot = f' transform="rotate({angle} {x} {y})"' if angle else ""
        out.append(f'<path d="{head_path}" fill="{color}"{rot}/>')
    return out


def mini_logo(x, y, scale=1):
    return grid_rects(logo_grid(), LOGO_COLORS, x, y, scale)


def svg(w, h, label, body, panel=True):
    head = [
        f'<svg xmlns="http://www.w3.org/2000/svg" width="{w}" height="{h}" viewBox="0 0 {w} {h}" '
        f'role="img" aria-label="{esc(label)}" font-family="{esc(FONT)}">',
        f"<title>{esc(label)}</title>",
    ]
    if panel:
        head += [
            "<defs>",
            '<pattern id="dots" width="16" height="16" patternUnits="userSpaceOnUse">'
            f'<rect x="7" y="7" width="2" height="2" fill="{DOT}"/></pattern>',
            "</defs>",
            f'<path d="{notched(0, 0, w, h, 6)}" fill="{BG}"/>',
            f'<path d="{notched(0, 0, w, h, 6)}" fill="url(#dots)"/>',
        ]
    return "\n".join(head + body + ["</svg>", ""])


def header(s):
    return text(32, 38, s, size=12, fill=MUTED, bold=True, spacing="2")


def save(name, content):
    path = os.path.join(OUT, name)
    with open(path, "w", encoding="utf-8", newline="\n") as f:
        f.write(content)
    print("wrote", os.path.relpath(path))


# --------------------------------------------------------------------------
# Graphics
# --------------------------------------------------------------------------


def logo_svg():
    body = ['<g shape-rendering="crispEdges">'] + grid_rects(logo_grid(), LOGO_COLORS) + ["</g>"]
    return svg(32, 32, "t3aw logo: a pixel-art robot worker with a hard hat", body, panel=False).replace(
        'width="32" height="32"', 'width="256" height="256"'
    )


def banner_svg():
    w, h = 1200, 340
    b = ['<g shape-rendering="crispEdges">']
    b += grid_rects(logo_grid(), LOGO_COLORS, 64, 26, 9)
    b += wordmark(392, 64, 16, {"t": TEXT, "3": AMBER, "a": TEXT, "w": TEXT}, shadow=INK)
    b += ["</g>"]
    b += text(394, 236, "Agentic worker for T3 Code", size=30, bold=True)
    b += text(394, 276, "Ready issues from GitHub Projects or Jira", size=19, fill=MUTED)
    b += text(394, 302, "become T3 Code sessions, a few at a time.", size=19, fill=MUTED)
    # A pixel board on the right: one card moving through the statuses.
    cards = [("Ready", BLUE, 76), ("In Progress", AMBER, 148), ("In Review", GREEN, 220)]
    for label, color, y in cards:
        b += box(930, y, 220, 52, stroke=color)
        b += [f'<rect x="946" y="{y + 20}" width="12" height="12" fill="{color}"/>']
        b += text(970, y + 31, label, size=16, bold=True)
    b += arrow([(1040, 128), (1040, 148)], MUTED)
    b += arrow([(1040, 200), (1040, 220)], MUTED)
    return svg(w, h, "t3aw: agentic worker for T3 Code", b)


def overview_svg():
    w, h = 960, 456
    b = header("HOW t3aw WORKS")

    # Trackers
    b += box(24, 64, 256, 248, shadow=False, fill="none", dash="4 4")
    b += text(40, 88, "TRACKERS", size=12, fill=MUTED, bold=True, spacing="2")
    b += box(40, 104, 224, 72, stroke=BLUE)
    b += text(56, 134, "GitHub Project", size=16, bold=True)
    b += text(56, 158, "Projects v2 · GraphQL", size=13, fill=MUTED)
    b += box(40, 208, 224, 72, stroke=BLUE)
    b += text(56, 238, "Jira", size=16, bold=True)
    b += text(56, 262, "Jira Cloud · acli", size=13, fill=MUTED)

    # t3aw
    b += box(372, 64, 232, 248, stroke=AMBER)
    b += ['<g shape-rendering="crispEdges">'] + mini_logo(386, 76) + ["</g>"]
    b += text(428, 98, "t3aw", size=20, bold=True)
    b += text(428, 118, "polls every 60 s", size=13, fill=MUTED)
    steps = ["load ready items", "free ended slots", "set In Progress", "start a session"]
    for i, s in enumerate(steps):
        y = 160 + i * 26
        b += text(390, y, str(i + 1), size=14, fill=AMBER, bold=True)
        b += text(412, y, s, size=14)
    b += text(390, 288, "slots", size=13, fill=MUTED)
    for i in range(3):
        x = 442 + i * 22
        filled = i < 2
        b += [
            f'<rect x="{x}" y="275" width="16" height="16" fill="{AMBER if filled else BOX}" '
            f'stroke="{AMBER}" stroke-width="2"/>'
        ]
    b += text(512, 288, "2 of 3", size=13, fill=MUTED)

    # State file
    b += ['<line x1="488" y1="312" x2="488" y2="344" stroke="' + EDGE + '" stroke-width="2" stroke-dasharray="4 4"/>']
    b += box(404, 344, 168, 52)
    b += text(420, 366, "state file", size=14, bold=True)
    b += text(420, 386, "claims · threads", size=13, fill=MUTED)

    # Tracker <-> t3aw
    for top in (104, 208):
        b += arrow([(264, top + 24), (372, top + 24)], MUTED)
        b += text(318, top + 16, "poll", size=13, fill=MUTED, anchor="middle")
        b += arrow([(372, top + 48), (264, top + 48)], AMBER)
        b += text(318, top + 66, "In Progress", size=13, fill=AMBER, anchor="middle")

    # T3 Code
    b += box(700, 64, 236, 304, shadow=False, fill="none", dash="4 4")
    b += text(716, 88, "T3 CODE", size=12, fill=MUTED, bold=True, spacing="2")
    b += box(716, 104, 176, 60, stroke=CYAN)
    b += text(730, 130, "scheduled task", size=15, bold=True)
    b += text(730, 150, "webhook trigger", size=13, fill=MUTED)
    b += box(716, 180, 176, 60, stroke=CYAN)
    b += text(730, 206, "t3 CLI", size=15, bold=True)
    b += text(730, 226, "same machine", size=13, fill=MUTED)
    b += box(716, 272, 176, 76, stroke=CYAN, fill="#1a2a3a")
    b += text(730, 298, "agent session", size=15, bold=True)
    b += text(730, 318, "worktree if set up", size=13, fill=MUTED)
    b += text(730, 336, "→ draft PR", size=13, fill=MUTED)
    # bus from both entry points into the session
    b += arrow([(892, 134), (914, 134), (914, 312), (892, 312)], MUTED)
    b += ['<polyline points="892,210 914,210" fill="none" stroke="' + MUTED + '" stroke-width="2"/>']

    # t3aw -> T3 Code
    b += arrow([(604, 134), (716, 134)], AMBER)
    b += text(652, 124, "webhook", size=13, fill=AMBER, anchor="middle")
    b += arrow([(604, 210), (716, 210)], AMBER)
    b += text(652, 200, "cli", size=13, fill=AMBER, anchor="middle")

    # agent -> tracker
    b += arrow([(804, 348), (804, 428), (152, 428), (152, 312)], CYAN)
    b += text(
        478,
        418,
        "agent comments, sets Needs Info · In Review · Blocked (gh / acli)",
        size=13,
        fill=CYAN,
        anchor="middle",
    )
    return svg(
        w,
        h,
        "t3aw polls GitHub and Jira, sets ready items to In Progress and starts a T3 Code "
        "session for each through a webhook or the t3 CLI; the agent reports back on the issue.",
        b,
    )


def status_box(x, y, name, role, color, w=160, role_size=13):
    out = box(x, y, w, 56, stroke=color)
    out += [f'<rect x="{x + 14}" y="{y + 15}" width="10" height="10" fill="{color}"/>']
    out += text(x + 32, y + 25, name, size=15, bold=True)
    out += text(x + 32, y + 44, role, size=role_size, fill=MUTED)
    return out


def lifecycle_svg():
    w, h = 960, 420
    b = header("STATUS LIFECYCLE")

    # the slot region around In Progress
    b += box(280, 148, 196, 116, shadow=False, fill="none", stroke=AMBER, dash="4 4", sw=1.5)
    b += text(294, 172, "holds a slot", size=12, fill=AMBER)

    b += status_box(40, 184, "Ready", "ready", BLUE, w=130)
    b += status_box(296, 184, "In Progress", "in_progress", AMBER, w=164)
    b += status_box(700, 88, "Needs Info", "question", VIOLET)
    b += status_box(700, 184, "In Review", "review, optional", GREEN, role_size=12)
    b += status_box(700, 280, "Blocked", "failed, optional", RED, role_size=12)

    # Ready -> In Progress
    b += arrow([(170, 212), (296, 212)], AMBER)
    b += text(225, 203, "claims", size=13, fill=AMBER, anchor="middle")

    # fan-out, set by the agent
    b += arrow([(460, 200), (520, 200), (520, 116), (700, 116)], CYAN)
    b += text(536, 107, "asks in the issue", size=13, fill=CYAN)
    b += arrow([(460, 212), (700, 212)], CYAN)
    b += text(536, 203, "opens a draft PR", size=13, fill=CYAN)
    b += arrow([(460, 224), (520, 224), (520, 308), (700, 308)], CYAN)
    b += text(536, 299, "is blocked", size=13, fill=CYAN)
    b += text(536, 328, "or session ended", size=13, fill=AMBER)

    # back to Ready, moved by you
    for y in (116, 212, 308):
        b += [f'<polyline points="860,{y} 892,{y}" fill="none" stroke="{TEXT}" stroke-width="2"/>']
    b += arrow([(892, 308), (892, 62), (105, 62), (105, 184)], TEXT)
    b += text(498, 54, "you answer, review or unblock → back to Ready", size=13, anchor="middle")
    b += text(498, 82, "cli: the same T3 thread continues", size=13, fill=MUTED, anchor="middle")

    # start failed
    b += arrow([(360, 240), (360, 320), (90, 320), (90, 240)], AMBER, dashed=True)
    b += text(225, 340, "start failed → reverted", size=13, fill=AMBER, anchor="middle")

    # legend
    lx = 40
    for label, color in (("t3aw", AMBER), ("agent", CYAN), ("you", TEXT)):
        b += [f'<rect x="{lx}" y="386" width="24" height="2" fill="{color}"/>']
        b += text(lx + 32, 392, label, size=13, fill=MUTED)
        lx += 120
    return svg(
        w,
        h,
        "Status lifecycle: t3aw moves Ready to In Progress; the agent moves it to Needs Info, "
        "In Review or Blocked; you move it back to Ready, where the same thread continues.",
        b,
    )


def card(x, y, label, color, w=96):
    out = box(x, y, w, 52, stroke=color)
    out += text(x + w // 2, y + 32, label, size=15, bold=True, anchor="middle")
    return out


def slots_svg():
    w, h = 960, 372
    b = header("ONE POLL, SHARED SLOTS")

    # queues
    b += text(32, 104, "GitHub", size=16, bold=True)
    b += text(32, 124, "board order", size=13, fill=MUTED)
    b += card(232, 80, "#18", BLUE)
    b += card(344, 80, "#15", BLUE)
    b += card(456, 80, "#12", BLUE)
    b += text(392, 152, "waits: no slot", size=12, fill=MUTED, anchor="middle")

    b += text(32, 214, "Jira", size=16, bold=True)
    b += text(32, 234, "Rank order", size=13, fill=MUTED)
    b += text(32, 254, "jira.concurrency: 1", size=13, fill=AMBER)
    b += card(344, 190, "TEAM-9", BLUE)
    b += card(456, 190, "TEAM-7", BLUE)
    b += text(392, 262, "waits: own limit", size=12, fill=MUTED, anchor="middle")
    b += text(504, 68, "next", size=12, fill=MUTED, anchor="middle")

    # slots
    b += box(680, 56, 248, 264, shadow=False, fill="none", dash="4 4")
    b += text(696, 80, "concurrency: 3", size=14, bold=True)
    slots = [(96, "#9", "running", EDGE), (168, "#12", "started", AMBER), (240, "TEAM-7", "started", AMBER)]
    for y, ref, state, color in slots:
        b += box(696, y, 216, 56, stroke=color)
        b += text(712, y + 34, ref, size=15, bold=True)
        b += text(896, y + 34, state, size=13, fill=MUTED, anchor="end")

    # turns
    b += arrow([(552, 106), (616, 106), (616, 196), (696, 196)], AMBER)
    b += arrow([(552, 216), (640, 216), (640, 268), (696, 268)], AMBER)
    for x, y, n in ((584, 106, "1"), (596, 216, "2")):
        b += [f'<rect x="{x - 10}" y="{y - 10}" width="20" height="20" fill="{AMBER}"/>']
        b += text(x, y + 5, n, size=13, fill=INK, bold=True, anchor="middle")

    b += text(32, 344, "The turn passes on after every start, also into the next poll.", size=13, fill=MUTED)
    return svg(
        w,
        h,
        "Two free slots of three are filled in turns: GitHub #12 first, then Jira TEAM-7; "
        "TEAM-9 waits for Jira's own limit and #15 for a free slot.",
        b,
    )


def dispatchers_svg():
    w, h = 960, 432
    b = header("DISPATCHERS")
    # columns: t3aw 32..168, T3 Code entry 368..600, thread 744..928
    for top, kind, note in ((96, "webhook", "(default)"), (280, "cli", "(same machine)")):
        b += text(32, top - 20, kind, size=16, bold=True, fill=AMBER)
        b += text(32 + int(width(kind, 16)) + 12, top - 20, note, size=13, fill=MUTED)
        b += box(32, top, 136, 76, stroke=AMBER)
        b += text(48, top + 32, "t3aw", size=16, bold=True)
        b += box(368, top, 232, 76, stroke=CYAN)
        b += box(744, top, 184, 76, stroke=CYAN)
        b += arrow([(168, top + 38), (368, top + 38)], AMBER)
        b += arrow([(600, top + 38), (744, top + 38)], CYAN)

    # webhook
    b += text(48, 150, "JSON body", size=13, fill=MUTED)
    b += text(268, 124, "POST /api/hooks/…", size=13, fill=AMBER, anchor="middle")
    b += text(268, 156, "issue = untrusted data", size=12, fill=MUTED, anchor="middle")
    b += text(384, 124, "scheduled task", size=16, bold=True)
    b += text(384, 146, "the prompt lives here", size=13, fill=MUTED)
    b += text(384, 164, "t3aw prompt --t3-task", size=12, fill=MUTED)
    b += text(672, 124, "starts", size=13, fill=CYAN, anchor="middle")
    b += text(760, 128, "new thread", size=16, bold=True)
    b += text(760, 150, "every dispatch", size=13, fill=MUTED)
    b += text(32, 202, "t3aw does not see the thread: the slot is freed when the status changes.", size=13, fill=MUTED)

    b += ['<line x1="32" y1="224" x2="928" y2="224" stroke="' + EDGE + '" stroke-width="1" stroke-dasharray="4 4"/>']

    # cli
    b += text(48, 334, "runs t3", size=13, fill=MUTED)
    b += text(268, 308, "thread start", size=13, fill=AMBER, anchor="middle")
    b += text(268, 340, "thread send (resume)", size=12, fill=MUTED, anchor="middle")
    b += text(384, 308, "t3 CLI", size=16, bold=True)
    b += text(384, 330, "prompt on stdin", size=13, fill=MUTED)
    b += text(384, 348, "= trusted message", size=12, fill=MUTED)
    b += text(672, 308, "starts / sends", size=13, fill=CYAN, anchor="middle")
    b += text(760, 312, "T3 thread", size=16, bold=True)
    b += text(760, 334, "one per issue", size=13, fill=MUTED)
    b += arrow([(836, 356), (836, 404), (100, 404), (100, 356)], TEXT)
    b += text(468, 396, "thread show: ended, still In Progress? → slot freed, failed if set", size=12, fill=TEXT, anchor="middle")
    return svg(
        w,
        h,
        "Webhook: t3aw posts the issue to a T3 Code scheduled task that holds the prompt and starts "
        "a new thread each time. CLI: t3aw starts the thread with t3, watches it and continues it "
        "when the issue is ready again.",
        b,
    )


# --------------------------------------------------------------------------
# PNG export of the logo (nearest neighbour, transparent background).
# --------------------------------------------------------------------------


def hex_rgba(c):
    return (int(c[1:3], 16), int(c[3:5], 16), int(c[5:7], 16), 255)


def write_png(name, scale):
    grid = logo_grid()
    rows = []
    for r in grid:
        line = bytearray()
        for ch in r:
            px = bytes(hex_rgba(LOGO_COLORS[ch])) if ch != "." else bytes(4)
            line += px * scale
        rows += [bytes(line)] * scale
    size = 32 * scale
    raw = b"".join(b"\x00" + row for row in rows)

    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data) & 0xFFFFFFFF)

    png = (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", size, size, 8, 6, 0, 0, 0))
        + chunk(b"IDAT", zlib.compress(raw, 9))
        + chunk(b"IEND", b"")
    )
    path = os.path.join(OUT, name)
    with open(path, "wb") as f:
        f.write(png)
    print("wrote", os.path.relpath(path))


def main():
    save("logo.svg", logo_svg())
    save("banner.svg", banner_svg())
    save("overview.svg", overview_svg())
    save("lifecycle.svg", lifecycle_svg())
    save("slots.svg", slots_svg())
    save("dispatchers.svg", dispatchers_svg())
    write_png("logo-512.png", 16)


if __name__ == "__main__":
    main()
