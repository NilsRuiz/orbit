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
cat >"$rec/meta.json" <<'EOF'
{"version": "1.4.0", "t_ready": 1000.0, "t_start": 1010.0, "t_end": 1025.0, "t_stop": 1036.0,
 "terminal": {"t0": 999.0, "video": "terminal/t.webm"},
 "grafana": {"t0": 999.5, "video": "grafana/g.webm"}}
EOF

fail() { echo "FAIL: $*" >&2; exit 1; }

# 6 s of lead + 26 s of rollout at 4× speed: ~8 s, 1400 px wide, title bar included.
SPEED=4 "$here/compose-gif.sh" "$rec" "$tmp/out/demo.gif"
info=$(gifsicle --info "$tmp/out/demo.gif")
grep -q "logical screen 1400x" <<<"$info" || fail "width is not 1400: $info"
frames=$(awk '/images/ {print $3; exit}' <<<"$info")
[ "$frames" -ge 50 ] && [ "$frames" -le 80 ] || fail "$frames frames, expected ~64 (8 s at 8 fps)"

# Over the size limit: refused, nothing written.
if MAX_BYTES=1000 "$here/compose-gif.sh" "$rec" "$tmp/big.gif" 2>/dev/null; then fail "a GIF over the limit was accepted"; fi
[ ! -e "$tmp/big.gif" ] || fail "a GIF over the limit was written"

# A recording that never saw the rollout start is refused.
jq 'del(.t_start)' "$rec/meta.json" >"$tmp/m" && mv "$tmp/m" "$rec/meta.json"
if "$here/compose-gif.sh" "$rec" "$tmp/none.gif" 2>/dev/null; then fail "a recording without t_start was accepted"; fi
echo "compose-gif: ok"
