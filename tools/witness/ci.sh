#!/bin/sh
# Drives the newest build (Linux or macOS) through its UI scenarios, each in an app of its own
# with its own data folder. Prints the output of the ones that fail and keeps their
# logs and screenshots in ~/gormlin-witness-out/failed.
set -eu
cd "$(dirname -- "$0")/../.."
out="$HOME/gormlin-witness-out"
rm -rf "$out/ci" "$out/failed"
mkdir -p "$out/ci" "$out/failed"
one='
s=$1; d=$2/ci/$s; start=$(date +%s); mkdir -p "$d"
if node tools/witness/ui-controls.mjs --limit-seconds 300 --scenarios "$s" --data-root "$2/witness-ci-$s" --out "$d" >"$d/output.txt" 2>&1
then echo "ok      $s $(( $(date +%s) - start ))s"
else echo "FAILED  $s $(( $(date +%s) - start ))s"; mv "$d" "$2/failed/$s"; fi'
# One at a time per processor: GitHub's Linux runners have 4, its Macs 3.
grep -v '^#' tools/witness/ci-scenarios.txt | xargs -P "$(getconf _NPROCESSORS_ONLN)" -I '{}' sh -c "$one" one '{}' "$out"
failed=$(ls "$out/failed")
[ -n "$failed" ] || exit 0
for s in $failed; do printf '\n===== %s =====\n' "$s"; tail -n 40 "$out/failed/$s/output.txt"; done
exit 1
