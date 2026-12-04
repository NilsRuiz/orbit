#!/usr/bin/env bash
# Turns a recording of hack/demo/record.py into the README's demo GIF: an opening card on
# how to read it, then the terminal and Grafana side by side, each under its own title,
# sped up with pauses at the key moments, and checked to stay under GitHub's 10 MB.
#
#   hack/demo/compose-gif.sh .cache/demo/cross-cloud-<date> docs/images/demo/cross-cloud.gif
#
# SPEED (default 4): playback speed, said in the title bar. LEAD (default 6): real seconds
# kept before Flux applied the release. INTRO (default 8): seconds of the opening card, 0
# for none. PAUSE (default 2.5): seconds the GIF holds at each key moment, PAUSE_AFTER
# (default 3) real seconds after it, once the terminal shows it. FPS (default 8), WIDTH
# (default 1400), COLORS (default 128), LOSSY (gifsicle, default 60): the size levers.
# TITLE: the title bar's text.
set -euo pipefail

rec=${1:?usage: compose-gif.sh <recording dir> <out.gif>}
out=${2:?usage: compose-gif.sh <recording dir> <out.gif>}
SPEED=${SPEED:-4} LEAD=${LEAD:-6} INTRO=${INTRO:-8} PAUSE=${PAUSE:-2.5} PAUSE_AFTER=${PAUSE_AFTER:-3}
FPS=${FPS:-8} WIDTH=${WIDTH:-1400} COLORS=${COLORS:-128} LOSSY=${LOSSY:-60}
TITLE=${TITLE:-"Orbit · a GitOps rollout across GKE and Scaleway · recorded live, ${SPEED}× speed"}
LEFT_TITLE="KUBERNETES CONTROL PLANE · live, from the hub's API (kubectl)"
RIGHT_TITLE="GRAFANA DASHBOARD · Prometheus metrics, scraped every 30 s"
MAX_BYTES=${MAX_BYTES:-10000000} # GitHub does not render README images above 10 MB
BAND=36                          # height of each half's title band, as record.py's intro card expects

for t in ffmpeg ffprobe gifsicle jq; do
  command -v "$t" >/dev/null || { echo "$t not found (hack/demo/README.md)" >&2; exit 1; }
done
meta="$rec/meta.json"
[ -f "$meta" ] || { echo "$meta not found: not a recording of hack/demo/record.py" >&2; exit 1; }
jq -e '.t_start and .t_stop' "$meta" >/dev/null || { echo "$meta: the recording did not see the rollout" >&2; exit 1; }
term="$rec/$(jq -r .terminal.video "$meta")"
graf="$rec/$(jq -r .grafana.video "$meta")"

# One clock for both videos: cut each from LEAD seconds before the release to the stop.
read -r term_ss graf_ss dur < <(jq -r --argjson lead "$LEAD" '
  ([.t_start - $lead, .t_ready] | max) as $from
  | [($from - .terminal.t0), ($from - .grafana.t0), (.t_stop - $from)]
  | map(. * 1000 | round / 1000) | @tsv' "$meta")

# The pauses: each key moment, on the cut's clock, adds PAUSE seconds to every later
# frame's time; fps then fills each gap by repeating the frame before it.
read -r pauses held < <(jq -r --argjson lead "$LEAD" --argjson after "$PAUSE_AFTER" --argjson dur "$dur" '
  ([.t_start - $lead, .t_ready] | max) as $from
  | [(.moments // [])[] | .t - $from + $after | select(. > 0 and . < $dur) | . * 100 | round / 100]
  | [(map("gte(T,\(.))") | if length == 0 then "0" else join("+") end), length] | @tsv' "$meta")

IFS=x read -r term_w term_h < <(ffprobe -v error -select_streams v -show_entries stream=width,height -of csv=p=0:s=x "$term")
read -r graf_w < <(ffprobe -v error -select_streams v -show_entries stream=width -of csv=p=0 "$graf")
full_w=$((term_w + graf_w)) full_h=$((term_h + BAND))

intro_in=() intro_graph="" join="[main]"
intro_png="$rec/$(jq -r '.intro // empty' "$meta")"
if [ "$INTRO" != 0 ] && [ -f "$intro_png" ]; then
  intro_in=(-loop 1 -framerate "$FPS" -t "$INTRO" -i "$intro_png")
  intro_graph="[2:v]scale=${full_w}:${full_h},setsar=1,fps=${FPS},format=rgb24[intro];"
  join="[intro][main]concat=n=2:v=1:a=0,"
else
  INTRO=0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# drawtext's texts go through files: no quoting of them in the filter graph.
printf '%s' "$TITLE" >"$tmp/title.txt"
printf '%s' "$LEFT_TITLE" >"$tmp/left.txt"
printf '%s' "$RIGHT_TITLE" >"$tmp/right.txt"
label="font='DejaVu Sans\\:style=Bold':fontsize=20:y=9" # quoted, so the escaped colon reaches fontconfig
ffmpeg -hide_banner -loglevel error -y \
  -ss "$term_ss" -t "$dur" -i "$term" \
  -ss "$graf_ss" -t "$dur" -i "$graf" \
  "${intro_in[@]}" \
  -filter_complex "
    ${intro_graph}
    [0:v][1:v]hstack=inputs=2,
    pad=iw:ih+${BAND}:0:${BAND}:color=0x11111b,
    drawtext=textfile=${tmp}/left.txt:${label}:fontcolor=0x89b4fa:x=14,
    drawtext=textfile=${tmp}/right.txt:${label}:fontcolor=0xf9e2af:x=${term_w}+14,
    setpts='(T/${SPEED}+${PAUSE}*(${pauses}))/TB',fps=${FPS},setsar=1,format=rgb24[main];
    ${join}scale=${WIDTH}:-2:flags=lanczos,
    pad=iw:ih+40:0:40:color=0x11111b,
    drawtext=textfile=${tmp}/title.txt:font=DejaVu Sans:fontsize=18:fontcolor=0xcdd6f4:x=14:y=11,
    split[a][b];[a]palettegen=max_colors=${COLORS}:stats_mode=diff[p];
    [b][p]paletteuse=dither=bayer:bayer_scale=4:diff_mode=rectangle" \
  -loop 0 "$tmp/raw.gif"
gifsicle -O3 --lossy="$LOSSY" "$tmp/raw.gif" -o "$tmp/out.gif"

size=$(stat -c %s "$tmp/out.gif")
LC_ALL=C awk -v o="$out" -v f="$(gifsicle --info "$tmp/out.gif" | awk '/images/ {print $3; exit}')" -v s="$size" \
  -v r="$(stat -c %s "$tmp/raw.gif")" -v d="$dur" -v sp="$SPEED" -v i="$INTRO" -v n="$held" -v p="$PAUSE" \
  'BEGIN { printf "%s: %d frames, %.1f MB (%.1f MB before gifsicle), %.0f s: %ss intro, %.0f s at %s× speed, %d pauses of %ss\n",
           o, f, s / 1e6, r / 1e6, i + d / sp + n * p, i, d / sp, sp, n, p }'
if [ "$size" -gt "$MAX_BYTES" ]; then
  echo "over GitHub's 10 MB: not written. Try FPS=6, LOSSY=100, WIDTH=1200 or SPEED=5." >&2
  exit 1
fi
mkdir -p "$(dirname "$out")"
cp "$tmp/out.gif" "$out"
