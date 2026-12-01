#!/bin/sh
# status-sample.sh: append one `bitc status --json` sample, as a single line, to a daily file.
# Run it from a timer (docs/status-timer.md). The bitc found on PATH is used.
#
# Samples go to $STATE/samples/status-YYYY-MM-DD.jsonl, one JSON object per line, where STATE is
# $XDG_STATE_HOME/bitc (when XDG_STATE_HOME is set and non-empty) or $HOME/.local/state/bitc. The
# directory is created 0700 and the files 0600. After each sample the oldest daily files beyond
# the newest SAMPLE_KEEP are deleted; only regular files named exactly status-YYYY-MM-DD.jsonl are
# ever touched, and a symlink is never followed, counted or deleted.
#
# Environment:
#   SAMPLE_KEEP  how many daily files to keep, 1 to 9999, no leading zero (default 14)
#   SAMPLE_DATE  the UTC date YYYY-MM-DD to file the sample under (default today; for tests)
#   XDG_STATE_HOME, HOME  where the state directory is
#
# Exit codes: 0 sampled, 1 `bitc status --json` failed or printed nothing (nothing is written),
# 2 usage error or unsafe path (a bad SAMPLE_KEEP or SAMPLE_DATE, the day's path a symlink or not a
# regular file, or the samples path a symlink or not a directory).
set -eu
umask 077
LC_ALL=C; export LC_ALL

usage() { echo "status-sample: $*" >&2; exit 2; }

keep=${SAMPLE_KEEP-14}
case $keep in
  '' | 0* | *[!0-9]* | ?????*) usage "SAMPLE_KEEP must be 1 to 9999 with no leading zero, got '$keep'" ;;
esac

day=${SAMPLE_DATE:-$(date -u +%Y-%m-%d)}
case $day in
  [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]) ;;
  *) usage "SAMPLE_DATE must be YYYY-MM-DD, got '$day'" ;;
esac

if [ -n "${XDG_STATE_HOME:-}" ]; then state=$XDG_STATE_HOME/bitc; else state=$HOME/.local/state/bitc; fi
dir=$state/samples
file=$dir/status-$day.jsonl

[ ! -L "$dir" ] || usage "$dir is a symlink"
{ [ ! -e "$dir" ] || [ -d "$dir" ]; } || usage "$dir is not a directory"
mkdir -p "$dir"
{ [ ! -L "$file" ] && { [ ! -e "$file" ] || [ -f "$file" ]; }; } || usage "$file is a symlink or not a regular file"

tmp=$(mktemp "${TMPDIR:-/tmp}/status-sample.XXXXXX")
trap 'rm -f "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
bitc status --json >"$tmp" || { echo "status-sample: bitc status --json failed" >&2; exit 1; }
line=$(tr -d '\r\n' <"$tmp")
[ -n "$line" ] || { echo "status-sample: bitc status --json printed nothing" >&2; exit 1; }
printf '%s\n' "$line" >>"$file"

# rotate: keep the newest $keep daily files by name
total=0
for p in "$dir"/status-*.jsonl; do
  case ${p##*/} in
    status-[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].jsonl) ;;
    *) continue ;;
  esac
  { [ -f "$p" ] && [ ! -L "$p" ]; } || continue
  total=$((total + 1))
done
drop=$((total - keep))
for p in "$dir"/status-*.jsonl; do
  [ "$drop" -gt 0 ] || break
  case ${p##*/} in
    status-[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].jsonl) ;;
    *) continue ;;
  esac
  { [ -f "$p" ] && [ ! -L "$p" ]; } || continue
  rm -f -- "$p"
  drop=$((drop - 1))
done
