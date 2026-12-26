#!/bin/sh
# Drives the newest build (Linux or macOS) through its UI scenarios, each in an app of its own
# with its own data folder; on a Mac it then checks the app's own window, alone. Prints the output of
# the ones that fail and keeps their output and screenshots in ~/gormlin-witness-out/failed. The app's
# own log stays in ~/gormlin-witness-out/witness-ci-<scenario>/logs.
set -eu
cd "$(dirname -- "$0")/../.."
out="$HOME/gormlin-witness-out"
rm -rf "$out/ci" "$out/failed" "$out"/witness-ci-*
mkdir -p "$out/ci" "$out/failed"
# A scenario is in failed until it has ended well, so its files are kept even if this script is stopped.
# The harness's own limit says which step a scenario was in; limit.pl also covers launch and shutdown.
one='
s=$1; out=$2; d=$out/failed/$s; data=$out/witness-ci-$s; start=$(date +%s); mkdir -p "$d"
case $s in
  mac-window) set -- swift tools/witness/mac-window.swift dist/Gormlin.app "$data" "$d" ;;
  *) set -- node tools/witness/ui-controls.mjs --limit-seconds 300 --scenarios "$s" --data-root "$data" --out "$d" ;;
esac
if perl tools/witness/limit.pl 420 "$@" >"$d/output.txt" 2>&1
then echo "ok      $s $(( $(date +%s) - start ))s"; mv "$d" "$out/ci/"
else echo "FAILED  $s $(( $(date +%s) - start ))s"
fi'
# One at a time per processor: GitHub's Linux runners have 4, its Macs 3.
grep -v '^#' tools/witness/ci-scenarios.txt | xargs -P "$(getconf _NPROCESSORS_ONLN)" -I '{}' sh -c "$one" one '{}' "$out"
[ "$(uname -s)" != Darwin ] || sh -c "$one" one mac-window "$out"
failed=$(ls "$out/failed")
[ -n "$failed" ] || exit 0
for s in $failed; do printf '\n===== %s =====\n' "$s"; tail -n 40 "$out/failed/$s/output.txt"; done
exit 1
