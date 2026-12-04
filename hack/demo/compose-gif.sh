#!/usr/bin/env bash
# Turns a recording of hack/demo/record.py into the README's demo GIF: terminal and Grafana
# side by side, under a title bar, sped up, and checked to stay under GitHub's 10 MB.
#
#   hack/demo/compose-gif.sh .cache/demo/cross-cloud-<date> docs/images/demo/cross-cloud.gif
#
# SPEED (default 4): playback speed, said in the title bar. LEAD (default 6): real seconds
# kept before Flux applied the release. FPS (default 8), WIDTH (default 1400), COLORS
# (default 128), LOSSY (gifsicle, default 60): the size levers. TITLE: the title bar's text.
set -euo pipefail

rec=${1:?usage: compose-gif.sh <recording dir> <out.gif>}
out=${2:?usage: compose-gif.sh <recording dir> <out.gif>}
SPEED=${SPEED:-4} LEAD=${LEAD:-6} FPS=${FPS:-8} WIDTH=${WIDTH:-1400} COLORS=${COLORS:-128} LOSSY=${LOSSY:-60}
TITLE=${TITLE:-"Orbit · a GitOps rollout across GKE and Scaleway · recorded live, ${SPEED}× speed"}
MAX_BYTES=${MAX_BYTES:-10000000} # GitHub does not render README images above 10 MB

for t in ffmpeg gifsicle jq; do
  command -v "$t" >/dev/null || { echo "$t not found (hack/demo/README.md)" >&2; exit 1; }
done
meta="$rec/meta.json"
[ -f "$meta" ] || { echo "$meta not found: not a recording of hack/demo/record.py" >&2; exit 1; }
jq -e '.t_start and .t_stop' "$meta" >/dev/null || { echo "$meta: the recording did not see the rollout" >&2; exit 1; }

# One clock for both videos: cut each from LEAD seconds before the release to the stop.
read -r term_ss graf_ss dur < <(jq -r --argjson lead "$LEAD" '
  ([.t_start - $lead, .t_ready] | max) as $from
  | [($from - .terminal.t0), ($from - .grafana.t0), (.t_stop - $from)]
  | map(. * 1000 | round / 1000) | @tsv' "$meta")

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# drawtext's text goes through a file: no quoting of the title in the filter graph.
printf '%s' "$TITLE" >"$tmp/title.txt"
ffmpeg -hide_banner -loglevel error -y \
  -ss "$term_ss" -t "$dur" -i "$rec/$(jq -r .terminal.video "$meta")" \
  -ss "$graf_ss" -t "$dur" -i "$rec/$(jq -r .grafana.video "$meta")" \
  -filter_complex "
    [0:v][1:v]hstack=inputs=2,setpts=PTS/${SPEED},fps=${FPS},scale=${WIDTH}:-2:flags=lanczos,
    pad=iw:ih+40:0:40:color=0x11111b,
    drawtext=textfile=${tmp}/title.txt:font=DejaVu Sans:fontsize=18:fontcolor=0xcdd6f4:x=14:y=11,
    split[a][b];[a]palettegen=max_colors=${COLORS}:stats_mode=diff[p];
    [b][p]paletteuse=dither=bayer:bayer_scale=4:diff_mode=rectangle" \
  -loop 0 "$tmp/raw.gif"
gifsicle -O3 --lossy="$LOSSY" "$tmp/raw.gif" -o "$tmp/out.gif"

size=$(stat -c %s "$tmp/out.gif")
LC_ALL=C awk -v o="$out" -v f="$(gifsicle --info "$tmp/out.gif" | awk '/images/ {print $3; exit}')" -v s="$size" \
  -v r="$(stat -c %s "$tmp/raw.gif")" -v d="$dur" -v sp="$SPEED" \
  'BEGIN { printf "%s: %d frames, %.1f MB (%.1f MB before gifsicle), %.0f s at %s× speed\n", o, f, s / 1e6, r / 1e6, d / sp, sp }'
if [ "$size" -gt "$MAX_BYTES" ]; then
  echo "over GitHub's 10 MB: not written. Try FPS=6, LOSSY=100, WIDTH=1200 or SPEED=5." >&2
  exit 1
fi
mkdir -p "$(dirname "$out")"
cp "$tmp/out.gif" "$out"
