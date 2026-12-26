#!/bin/sh
# Drives the newest build (Linux or macOS) through its UI scenarios, each in an app of its own
# with its own data folder. Prints the output of the ones that fail and keeps their
# logs and screenshots in ~/gormlin-witness-out/failed.
set -eu
cd "$(dirname -- "$0")/../.."
out="$HOME/gormlin-witness-out"
rm -rf "$out/ci" "$out/failed"
mkdir -p "$out/ci" "$out/failed"
# A Mac has no timeout command. This kills the harness and the app it started when
# launch, scenario and shutdown together pass the limit; the harness's own shorter
# limit covers only the scenario, and says which step it was in.
deadline='
$t = shift; $p = fork; defined $p or die "fork: $!";
if (!$p) { setpgrp; exec @ARGV or exit 127 }
$SIG{ALRM} = sub { print STDERR "KILLED: still running after $t s\n"; kill "KILL", -$p };
alarm $t; 1 while waitpid($p, 0) != $p; exit($? != 0)'
one='
s=$1; d=$2/ci/$s; data=$2/witness-ci-$s; start=$(date +%s); mkdir -p "$d"
if perl -e "$3" 420 node tools/witness/ui-controls.mjs --limit-seconds 300 --scenarios "$s" --data-root "$data" --out "$d" >"$d/output.txt" 2>&1
then echo "ok      $s $(( $(date +%s) - start ))s"
else
  echo "FAILED  $s $(( $(date +%s) - start ))s"
  [ -e "$d/gormlin.log.jsonl" ] || cp "$data/logs/gormlin.log.jsonl" "$d/" || : # a killed harness did not copy it
  mv "$d" "$2/failed/$s"
fi'
# One at a time per processor: GitHub's Linux runners have 4, its Macs 3.
grep -v '^#' tools/witness/ci-scenarios.txt | xargs -P "$(getconf _NPROCESSORS_ONLN)" -I '{}' sh -c "$one" one '{}' "$out" "$deadline"
failed=$(ls "$out/failed")
[ -n "$failed" ] || exit 0
for s in $failed; do printf '\n===== %s =====\n' "$s"; tail -n 40 "$out/failed/$s/output.txt"; done
exit 1
