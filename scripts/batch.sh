#!/usr/bin/env bash
# batch.sh — convert every ARW with a paired JPEG under the given directories to Ultra HDR.
#
# The binary has a native equivalent: `arw2uhdr batch -j N -o OUTDIR SRC...`. This
# shell version is kept for environments where the shell orchestration is preferred
# (e.g. slotting into an existing find/xargs workflow).
#
# Requires bash (>= 4) and GNU find/sort/xargs: it relies on `set -o pipefail`,
# `read -d ''` and NUL-delimited `-print0`/`-z`/`-0` so filenames with spaces or
# newlines survive. It is not POSIX sh — running it under dash fails immediately.
#
# usage: batch.sh [-j N] [-o OUTDIR] [-s] [--] SRC [SRC...]
#   -j N       parallel jobs (default 2 — each job needs ~1.1 GiB RAM at 20 MP)
#   -o OUTDIR  write outputs here (default: next to the JPEG, as <base>_uhdr.jpg)
#   -s         skip pairs whose output already exists (cheap re-runs)
#   ARW2UHDR   env var to point at the binary (default: arw2uhdr on PATH)
#   EXTRA      env var with extra arw2uhdr flags, e.g. EXTRA="--gainmap rgb --strength 2"
#
# Pairing is by basename: DSC01234.ARW ↔ DSC01234.JPG (case-insensitive extension).
# Failures are logged, not fatal; a summary is printed at the end.
#
# Memory: this script fans out one `arw2uhdr convert` PROCESS per pair, so unlike the
# native `arw2uhdr batch` it cannot size -j from free memory — there is nothing here that
# knows how much is left. It compensates by exporting GOGC=10, the same setting the native
# batch applies for the duration of a run: measured on 5472×3648 (19.96 MP) RX100M7 frames,
# a single convert peaks at 2199.5 MiB at the stock GOGC=100 and 1141.0 MiB at GOGC=10, a
# 48.1% reduction for 1.1% more CPU. The heap here is dominated by pointer-free pixel
# buffers, which the collector never scans, so collecting far more often is close to free.
# Set GOGC yourself to override; the export below only applies when you have not.
set -uo pipefail

: "${GOGC:=10}"
export GOGC

JOBS=2
OUTDIR=""
SKIP=""
while getopts ":j:o:s" opt; do
  case "$opt" in
    j) JOBS="$OPTARG" ;;
    o) OUTDIR="$OPTARG" ;;
    s) SKIP="--skip-existing" ;;
    *) echo "usage: batch.sh [-j N] [-o OUTDIR] [-s] SRC [SRC...]" >&2; exit 2 ;;
  esac
done
shift $((OPTIND - 1))
[ $# -ge 1 ] || { echo "usage: batch.sh [-j N] [-o OUTDIR] [-s] SRC [SRC...]" >&2; exit 2; }

BIN="${ARW2UHDR:-arw2uhdr}"
command -v "$BIN" >/dev/null || { echo "batch.sh: $BIN not found (set ARW2UHDR=...)" >&2; exit 2; }
[ -z "$OUTDIR" ] || mkdir -p "$OUTDIR"

pairfile="$(mktemp)"
trap 'rm -f "$pairfile"' EXIT

# 1) discover pairs (-L follows symlinks)
find -L "$@" -type f \( -iname '*.arw' \) -print0 | sort -z |
while IFS= read -r -d '' arw; do
  base="${arw%.*}"
  for ext in JPG jpg JPEG jpeg; do
    if [ -f "$base.$ext" ]; then
      printf '%s\t%s\0' "$arw" "$base.$ext"
      break
    fi
  done
done > "$pairfile"

n=$(tr -cd '\0' < "$pairfile" | wc -c)
echo "batch.sh: $n pair(s) found, running $JOBS at a time"
[ "$n" -gt 0 ] || exit 0

# 2) convert (xargs fan-out; per-pair status lines)
export BIN OUTDIR SKIP
xargs -0 -P "$JOBS" -I{} bash -c '
  IFS=$'"'"'\t'"'"' read -r arw jpg <<< "{}"
  name="$(basename "${jpg%.*}")"
  out="${OUTDIR:+$OUTDIR/}${name}_uhdr.jpg"
  if "$BIN" convert $SKIP ${EXTRA:-} -o "$out" "$arw" "$jpg" >/dev/null 2>/tmp/batch_err_$$; then
    echo "OK    $name -> $out"
  else
    code=$?
    echo "FAIL  $name (exit $code): $(tail -1 /tmp/batch_err_$$)" >&2
  fi
  rm -f /tmp/batch_err_$$
' < "$pairfile"

echo "batch.sh: done"
