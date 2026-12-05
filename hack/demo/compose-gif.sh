#!/usr/bin/env bash
# Turns a recording of hack/demo/record.py into the README's demo GIF, in three parts:
#   1. the opening, built from the film's first frame: what is about to happen, in large
#      type, then the fields to follow, zoomed in (each satellite's cloud and version on the
#      left, the versions per cloud on the right);
#   2. the film: terminal and Grafana side by side, each under its title, sped up, held at
#      each key moment, under a subtitle in large type that says what just happened;
#   3. the film's last frame, held, then the closing card on it: the outcome.
# Every added part is a still: one frame each in the GIF. The result must stay under
# GitHub's 10 MB.
#
#   hack/demo/compose-gif.sh .cache/demo/cross-cloud-<date> docs/images/demo/cross-cloud.gif
#
# SPEED (default 4): playback speed, said in the title bar. LEAD (default 6): real seconds
# kept before Flux applied the release. PAUSE (default 2.5): seconds held at each key moment,
# PAUSE_AFTER (default 5) real seconds after it, once the terminal shows it (a refresh of
# the terminal view takes a few seconds on a cloud hub, its kubectl calls go over the
# Internet). OPENING (3), ZOOM (4 each), HOLD (2.5) and END (3): seconds of the opening
# message, of each zoomed field, of the film's last frame and of the closing card; INTRO=0
# drops the opening and the zooms, END=0 the last two. HEADLINE, SUBLINE, VERDICT,
# VERDICT_SUB replace the texts record.py worded. FPS (default 8), WIDTH (1400), COLORS
# (128), LOSSY (gifsicle, 60): the size levers. TITLE: the title bar's text.
set -euo pipefail

rec=${1:?usage: compose-gif.sh <recording dir> <out.gif>}
out=${2:?usage: compose-gif.sh <recording dir> <out.gif>}
SPEED=${SPEED:-4} LEAD=${LEAD:-6} PAUSE=${PAUSE:-2.5} PAUSE_AFTER=${PAUSE_AFTER:-5}
OPENING=${OPENING:-3} ZOOM=${ZOOM:-4} HOLD=${HOLD:-2.5} END=${END:-3} INTRO=${INTRO:-1}
FPS=${FPS:-8} WIDTH=${WIDTH:-1400} COLORS=${COLORS:-128} LOSSY=${LOSSY:-60}
TITLE=${TITLE:-"Orbit · a GitOps rollout across GKE and Scaleway · recorded live, ${SPEED}× speed"}
MAX_BYTES=${MAX_BYTES:-10000000} # GitHub does not render README images above 10 MB
BAND=36 SUBS=64                  # the halves' title band above, the subtitle band below

# Where the zoomed fields are, in the recording's pixels (record.py's sizes, dashboard.py's
# layout at ttyd's font size 16, the Orbit / Demo dashboard's grid). The terminal's table
# starts on its 10th line, a line is 19.2 px high.
TABLE_Y=$((BAND + 170)) LINE=19.2 TABLE_W=690
PANEL_X=16 PANEL_Y=$((BAND + 206)) PANEL_W=828 PANEL_H=258

for t in ffmpeg ffprobe gifsicle jq fc-match; do
  command -v "$t" >/dev/null || { echo "$t not found (hack/demo/README.md)" >&2; exit 1; }
done
meta="$rec/meta.json"
[ -f "$meta" ] || { echo "$meta not found: not a recording of hack/demo/record.py" >&2; exit 1; }
jq -e '.t_start and .t_stop' "$meta" >/dev/null || { echo "$meta: the recording did not see the rollout" >&2; exit 1; }
term="$rec/$(jq -r .terminal.video "$meta")"
graf="$rec/$(jq -r .grafana.video "$meta")"
term_w=$(ffprobe -v error -select_streams v -show_entries stream=width -of csv=p=0 "$term")

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# Font files rather than names: a name fontconfig cannot match exactly falls back to a font
# without ✔ and ✖.
bold="fontfile=$(fc-match -f '%{file}' 'DejaVu Sans:style=Bold')"
regular="fontfile=$(fc-match -f '%{file}' 'DejaVu Sans:style=Book')"
# drawtext's texts go through files: no quoting of them in the filter graph. mktemp, not a
# counter: txt runs in command substitutions, whose variables do not come back.
txt() { local f; f=$(mktemp "$tmp/text.XXXXXX"); printf '%s' "$1" >"$f"; printf '%s' "$f"; }
centered() { # <text> <font> <size> <colour> <y>: a drawtext filter, centred
  printf "drawtext=textfile=%s:%s:fontsize=%s:fontcolor=%s:x=(w-text_w)/2:y=%s" "$(txt "$1")" "$2" "$3" "$4" "$5"
}
text_of() { jq -r --arg k "$1" '.texts[$k] // empty' "$meta"; }
dim="drawbox=x=0:y=0:w=iw:h=ih:color=black@0.78:t=fill"

# --- 1. The film ----------------------------------------------------------------------------
# One clock for both videos: cut each from LEAD seconds before the release to the stop.
read -r term_ss graf_ss dur < <(jq -r --argjson lead "$LEAD" '
  ([.t_start - $lead, .t_ready] | max) as $from
  | [($from - .terminal.t0), ($from - .grafana.t0), (.t_stop - $from)]
  | map(. * 1000 | round / 1000) | @tsv' "$meta")

# The key moments on the cut's clock, PAUSE_AFTER seconds later (the terminal redrew). Each
# adds PAUSE seconds to every later frame's time, and fps fills the gap by repeating the
# frame before it. Its caption shows from its pause to the next moment's.
moments=$(jq -c --argjson lead "$LEAD" --argjson after "$PAUSE_AFTER" --argjson dur "$dur" \
  --argjson speed "$SPEED" --argjson pause "$PAUSE" '
  ([.t_start - $lead, .t_ready] | max) as $from
  | [(.moments // [])[] | {c: (.t - $from + $after | . * 100 | round / 100), caption: (.caption // "")}
     | select(.c > 0 and .c < $dur)] | sort_by(.c)
  | to_entries | map(.value + {start: (.value.c / $speed + $pause * .key | . * 100 | round / 100)})' "$meta")
held=$(jq length <<<"$moments")
pauses=$(jq -r 'map("gte(T,\(.c))") | if length == 0 then "0" else join("+") end' <<<"$moments")
subs=""
while IFS=$'\t' read -r start end caption; do
  subs+=",$(centered "$caption" "$bold" 36 0xf9e2af "h-${SUBS}+13"):enable='between(t,${start},${end})'"
done < <(jq -r '. as $m | to_entries[] | select(.value.caption != "")
  | [.value.start, ($m[.key + 1].start // 99999), .value.caption] | @tsv' <<<"$moments")

left=$(txt "KUBERNETES CONTROL PLANE · live, from the hub's API (kubectl)")
right=$(txt "GRAFANA DASHBOARD · Prometheus metrics, scraped every 30 s")
ffmpeg -hide_banner -loglevel error -y \
  -ss "$term_ss" -t "$dur" -i "$term" \
  -ss "$graf_ss" -t "$dur" -i "$graf" \
  -filter_complex "
    [0:v][1:v]hstack=inputs=2,
    pad=iw:ih+${BAND}+${SUBS}:0:${BAND}:color=0x11111b,
    drawtext=textfile=${left}:${bold}:fontsize=20:fontcolor=0x89b4fa:x=14:y=9,
    drawtext=textfile=${right}:${bold}:fontsize=20:fontcolor=0xf9e2af:x=${term_w}+14:y=9,
    setpts='(T/${SPEED}+${PAUSE}*(${pauses}))/TB',fps=${FPS}${subs},format=bgr0" \
  -c:v ffv1 "$tmp/film.mkv"
# The opening's frame: just before the first key moment, once Grafana has loaded.
ffmpeg -hide_banner -loglevel error -y -ss "$(jq -r '(.[0].start // 0.3) - 0.2 | if . < 0 then 0 else . end' <<<"$moments")" \
  -i "$tmp/film.mkv" -frames:v 1 "$tmp/first.png"
ffmpeg -hide_banner -loglevel error -y -sseof -1 -i "$tmp/film.mkv" -update 1 "$tmp/last.png"

# --- 2. The stills --------------------------------------------------------------------------
parts=() # <png> <seconds>, in order around the film
still() { # <out.png> <in.png> <filter graph on [0]>
  ffmpeg -hide_banner -loglevel error -y -i "$2" -filter_complex "$3" -frames:v 1 "$tmp/$1"
}
zoom() { # <out.png> <x> <y> <w> <h> <factor> <label> <hint>: a field, enlarged over the dimmed frame
  still "$1" "$tmp/first.png" "[0]split[a][b];[a]${dim}[bg];
    [b]crop=$4:$5:$2:$3,scale=iw*$6:-2:flags=lanczos,pad=iw+8:ih+8:4:4:color=0xf9e2af[z];
    [bg][z]overlay=(W-w)/2:250,
    $(centered "$7" "$bold" 44 0xf9e2af 110),$(centered "$8" "$regular" 30 0xa6adc8 175)"
}
headline=${HEADLINE:-$(text_of headline)}
if [ "$INTRO" != 0 ] && [ -n "$headline" ]; then
  still opening.png "$tmp/first.png" "[0]${dim},$(centered "$headline" "$bold" 64 white 'h/2-90'),
    $(centered "${SUBLINE:-$(text_of subline)}" "$regular" 34 0xa6adc8 'h/2+10')"
  rows=$(($(jq '.nodes // 3' "$meta") + 1))
  zoom zoom-left.png 0 "$TABLE_Y" "$TABLE_W" "$(awk -v r="$rows" -v l="$LINE" 'BEGIN { printf "%d", r * l + 10 }')" 2 \
    "Each satellite: its cloud, its version, its state" "Left: the hub's view, live"
  zoom zoom-right.png "$((term_w + PANEL_X))" "$PANEL_Y" "$PANEL_W" "$PANEL_H" 1.6 \
    "The versions on each cloud, over time" "Right: Grafana, from Prometheus"
  parts+=(opening.png "$OPENING" zoom-left.png "$ZOOM" zoom-right.png "$ZOOM")
else
  OPENING=0 ZOOM=0
fi
parts+=(film "")
verdict=${VERDICT:-$(text_of verdict)}
if [ "$END" != 0 ] && [ -n "$verdict" ]; then
  colour=0xa6e3a1
  [ "$(jq -r '.phase // empty' "$meta")" = Halted ] && colour=0xf38ba8
  still end.png "$tmp/last.png" "[0]${dim},$(centered "$verdict" "$bold" 64 "$colour" 'h/2-90'),
    $(centered "${VERDICT_SUB:-$(text_of verdict_sub)}" "$regular" 34 0xcdd6f4 'h/2+10')"
  # The last frame first, as filmed: Grafana's outcome bar shows only in the film's last
  # seconds (a counter's increase needs two scrapes), then the card dims it.
  cp "$tmp/last.png" "$tmp/hold.png"
  parts+=(hold.png "$HOLD" end.png "$END")
else
  END=0 HOLD=0
fi

# --- 3. The GIF -----------------------------------------------------------------------------
inputs=() graph="" i=0
while [ ${#parts[@]} -gt 0 ]; do
  part=${parts[0]} secs=${parts[1]}
  parts=("${parts[@]:2}")
  if [ "$part" = film ]; then
    inputs+=(-i "$tmp/film.mkv")
  else
    inputs+=(-loop 1 -framerate "$FPS" -t "$secs" -i "$tmp/$part")
  fi
  graph+="[$i:v]fps=${FPS},format=bgr0,setsar=1[v$i];"
  i=$((i + 1))
done
graph+="$(for ((k = 0; k < i; k++)); do printf '[v%d]' "$k"; done)concat=n=${i}:v=1:a=0,"
ffmpeg -hide_banner -loglevel error -y "${inputs[@]}" \
  -filter_complex "${graph}
    scale=${WIDTH}:-2:flags=lanczos,
    pad=iw:ih+40:0:40:color=0x11111b,
    drawtext=textfile=$(txt "$TITLE"):${regular}:fontsize=18:fontcolor=0xcdd6f4:x=14:y=11,
    split[a][b];[a]palettegen=max_colors=${COLORS}:stats_mode=diff[p];
    [b][p]paletteuse=dither=bayer:bayer_scale=4:diff_mode=rectangle" \
  -loop 0 "$tmp/raw.gif"
gifsicle -O3 --lossy="$LOSSY" "$tmp/raw.gif" -o "$tmp/out.gif"

size=$(stat -c %s "$tmp/out.gif")
LC_ALL=C awk -v o="$out" -v f="$(gifsicle --info "$tmp/out.gif" | awk '/images/ {print $3; exit}')" -v s="$size" \
  -v r="$(stat -c %s "$tmp/raw.gif")" -v d="$dur" -v sp="$SPEED" -v n="$held" -v p="$PAUSE" \
  -v op="$OPENING" -v z="$ZOOM" -v e="$END" -v h="$HOLD" \
  'BEGIN { printf "%s: %d frames, %.1f MB (%.1f MB before gifsicle), %.0f s: %.1f s opening and zooms, %.0f s at %s× speed, %d pauses of %ss, %s s on the last frame, %s s closing\n",
           o, f, s / 1e6, r / 1e6, op + 2 * z + d / sp + n * p + h + e, op + 2 * z, d / sp, sp, n, p, h, e }'
if [ "$size" -gt "$MAX_BYTES" ]; then
  echo "over GitHub's 10 MB: not written. Try FPS=6, LOSSY=100, WIDTH=1200 or SPEED=5." >&2
  exit 1
fi
mkdir -p "$(dirname "$out")"
cp "$tmp/out.gif" "$out"
