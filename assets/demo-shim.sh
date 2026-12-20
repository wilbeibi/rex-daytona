#!/usr/bin/env bash
# Staged demo shim for assets/demo.tape.
# Replays rbox's Daytona glyph chase loader and its measured output formats
# without making Daytona API calls. The "remote" shell is a local bash with a
# Daytona-style prompt; real boxes print the same lines.

# _daytona_chase DURATION "AT|STEP"... animates the loader on stderr.
_daytona_chase() {
  python3 - "$@" <<'PY'
import math, sys, time

duration = float(sys.argv[1])
steps = [(float(a), label) for a, label in (arg.split("|", 1) for arg in sys.argv[2:])]
bars = [
    [(54.445, 48.434), (88.634, 48.434), (88.634, 131.057), (54.445, 131.057)],
    [(88.634, 84.613), (173.246, 0.000), (197.422, 24.175), (112.809, 108.788)],
    [(148.464, 74.076), (262.426, 74.076), (262.426, 108.265), (148.464, 108.265)],
    [(174.106, 132.440), (198.281, 108.265), (274.835, 184.819), (250.660, 208.994)],
    [(174.106, 168.094), (208.294, 168.094), (208.294, 270.660), (174.106, 270.660)],
    [(150.454, 193.736), (174.629, 217.911), (106.133, 286.407), (81.958, 262.232)],
    [(14.558, 193.736), (114.275, 193.736), (114.275, 227.925), (14.558, 227.925)],
    [(24.175, 105.102), (89.157, 170.084), (64.982, 194.259), (0.000, 129.277)],
]
norm = [[((x - 137.4) / 148.0, (y - 143.2) / 148.0) for x, y in q] for q in bars]
bits = [[0x01, 0x08], [0x02, 0x10], [0x04, 0x20], [0x40, 0x80]]
cols, rows = 10, 5
bg, fg = (30, 30, 46), (240, 244, 255)  # Catppuccin Mocha

def in_quad(px, py, q):
    pos = neg = 0
    for i in range(4):
        ax, ay = q[i]
        bx, by = q[(i + 1) % 4]
        c = (bx - ax) * (py - ay) - (by - ay) * (px - ax)
        if c > 0: pos += 1
        elif c < 0: neg += 1
    return pos == 0 or neg == 0

grid = []
for r in range(rows):
    row = []
    for c in range(cols):
        mask, hits, total = 0, [0] * 8, 0
        for dy in range(4):
            ny = (r * 4 + dy + 0.5) / (rows * 4) * 2.16 - 1.08
            for dx in range(2):
                nx = (c * 2 + dx + 0.5) / (cols * 2) * 2.16 - 1.08
                for bi, q in enumerate(norm):
                    if in_quad(nx, ny, q):
                        mask |= bits[dy][dx]
                        hits[bi] += 1
                        total += 1
                        break
        row.append((mask, hits, total))
    grid.append(row)

out = sys.stderr
out.write("\x1b[?25l")
out.flush()
start = time.monotonic()
first = True
while True:
    t = time.monotonic() - start
    if t >= duration:
        break
    step = steps[0][1]
    for at, label in steps:
        if t >= at:
            step = label
    wave = (t * 5.5) % 8.0
    bi_val = [1.0 if ((wave - i) % 8.0) < 1.0 else 0.22 + 0.78 * math.exp(-(((wave - i) % 8.0) - 1.0) * 0.72) for i in range(8)]
    buf = ["\x1b[?2026h"]
    if not first:
        buf.append(f"\x1b[{rows}A")
    first = False
    for r in range(rows):
        buf.append("\r\x1b[2K  ")
        for mask, hits, total in grid[r]:
            if mask == 0:
                buf.append(" ")
                continue
            inten = sum(hits[i] * bi_val[i] for i in range(8)) / total
            k = 0.18 + 0.82 * inten
            rr = round(bg[0] + (fg[0] - bg[0]) * k)
            gg = round(bg[1] + (fg[1] - bg[1]) * k)
            bb = round(bg[2] + (fg[2] - bg[2]) * k)
            buf.append(f"\x1b[38;2;{rr};{gg};{bb}m{chr(0x2800 + mask)}\x1b[0m")
        if r == rows // 2:
            buf.append(f"   \x1b[1m{step}\x1b[0m")
        buf.append("\n")
    buf.append("\x1b[?2026l")
    out.write("".join(buf))
    out.flush()
    time.sleep(1.0 / 24.0)

clear = ["\x1b[?2026h", f"\x1b[{rows}A"] + ["\r\x1b[2K\n"] * rows + [f"\x1b[{rows}A\r", "\x1b[?25h\x1b[?2026l"]
out.write("".join(clear))
out.flush()
PY
}

# _remote_shell NAME stands in for the ssh session that rbox opens: a login shell,
# so `exit` prints what a real session prints.
_remote_shell() {
  local home
  home=$(mktemp -d)
  printf '%s\n' \
    "PS1='\[\e[38;5;111m\]daytona:$1\[\e[0m\] ~ \$ '" \
    'uname() { echo Linux; }' > "$home/.bash_profile"
  HOME="$home" bash --login -i
  # ssh names the Daytona gateway here, as measured on 2026-12-20.
  printf 'Connection to ssh.fra-1.eu-central.daytona.com closed.\n' >&2
}

rbox() {
  case "${1:-}" in
    new)
      local name="${2:-work}"
      _daytona_chase 3.4 \
        "0|creating sandbox $name" \
        "0.85|starting rex server" \
        "1.55|writing ssh entry $name.rbox" \
        "2.15|registering rex host $name.rbox" \
        "2.75|checking rex over ssh"
      printf '%s is ready (Rex host %s.rbox)\n' "$name" "$name" >&2
      _remote_shell "$name"
      ;;
    pause)
      sleep 0.15
      printf 'Paused %s\n' "${2:-work}"
      ;;
    ls)
      sleep 0.10
      printf 'NAME  STATE   LEFT  SIZE                        REGION            REX HOST   ID\n'
      printf 'work  paused  -     0.5-16 cores, 1-32 GiB RAM  eu-central-fra-1  work.rbox  sbx_T3G4...\n'
      ;;
    *)
      local name="$1"
      _daytona_chase 1.7 \
        "0|finding $name" \
        "0.3|waking sandbox $name (paused)" \
        "1.2|writing ssh entry $name.rbox"
      _remote_shell "$name"
      ;;
  esac
}
