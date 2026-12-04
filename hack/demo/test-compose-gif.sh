#!/usr/bin/env bash
# Smoke test of compose-gif.sh on a synthetic recording (two ffmpeg test videos and their
# meta.json): no cluster, no browser. Run by make test-demo and the hack workflow.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
rec="$tmp/rec"
mkdir -p "$rec/terminal" "$rec/grafana"

# 40 s of each side, the sizes record.py films; Grafana's video starts 0.5 s later.
ffmpeg -hide_banner -loglevel error -f lavfi -i "testsrc2=size=840x720:rate=25:duration=40" \
  -c:v libvpx -b:v 1M "$rec/terminal/t.webm"
ffmpeg -hide_banner -loglevel error -f lavfi -i "testsrc2=size=860x720:rate=25:duration=40" \
  -c:v libvpx -b:v 1M "$rec/grafana/g.webm"
# The opening card, at the size of the two halves and their title band.
ffmpeg -hide_banner -loglevel error -f lavfi -i "color=c=0x1e1e2e:size=1700x756" -frames:v 1 "$rec/intro.png"
# Two key moments inside the cut, one before it (ignored).
cat >"$rec/meta.json" <<'EOF'
{"version": "1.4.0", "t_ready": 1000.0, "t_start": 1010.0, "t_end": 1025.0, "t_stop": 1036.0,
 "moments": [{"t": 1001.0, "what": "before the cut"}, {"t": 1010.0, "what": "release applied"},
             {"t": 1025.0, "what": "Succeeded, wave index 1"}],
 "intro": "intro.png",
 "terminal": {"t0": 999.0, "video": "terminal/t.webm"},
 "grafana": {"t0": 999.5, "video": "grafana/g.webm"}}
EOF

fail() { echo "FAIL: $*" >&2; exit 1; }

# Seconds a GIF plays: gifsicle merges identical frames into one longer frame, so the
# frame count says nothing of a pause; the duration does.
seconds_of() { ffprobe -v error -show_entries format=duration -of csv=p=0 "$1" | awk '{ printf "%d", $1 + 0.5 }'; }
in_range() { [ "$1" -ge "$2" ] && [ "$1" -le "$3" ]; }

# 6 s of lead + 26 s of rollout at 4× speed (8 s), 2 pauses of 2.5 s, an 8 s intro: 21 s,
# 1400 px wide with the title bar.
SPEED=4 "$here/compose-gif.sh" "$rec" "$tmp/out/demo.gif"
info=$(gifsicle --info "$tmp/out/demo.gif")
grep -q "logical screen 1400x" <<<"$info" || fail "width is not 1400: $info"
secs=$(seconds_of "$tmp/out/demo.gif")
in_range "$secs" 20 22 || fail "plays ${secs}s, expected 21 s"

# Without the intro (INTRO=0) and without pauses (PAUSE=0): the cut alone, 8 s.
INTRO=0 PAUSE=0 "$here/compose-gif.sh" "$rec" "$tmp/plain.gif" >/dev/null
secs=$(seconds_of "$tmp/plain.gif")
in_range "$secs" 7 9 || fail "plays ${secs}s without intro and pauses, expected 8 s"
# The pauses alone add 5 s.
INTRO=0 "$here/compose-gif.sh" "$rec" "$tmp/paused.gif" >/dev/null
secs=$(seconds_of "$tmp/paused.gif")
in_range "$secs" 12 14 || fail "plays ${secs}s with pauses only, expected 13 s"

# Over the size limit: refused, nothing written.
if MAX_BYTES=1000 "$here/compose-gif.sh" "$rec" "$tmp/big.gif" 2>/dev/null; then fail "a GIF over the limit was accepted"; fi
[ ! -e "$tmp/big.gif" ] || fail "a GIF over the limit was written"

# A recording that never saw the rollout start is refused.
jq 'del(.t_start)' "$rec/meta.json" >"$tmp/m" && mv "$tmp/m" "$rec/meta.json"
if "$here/compose-gif.sh" "$rec" "$tmp/none.gif" 2>/dev/null; then fail "a recording without t_start was accepted"; fi
echo "compose-gif: ok"
