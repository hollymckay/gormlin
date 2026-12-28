#!/bin/sh
# One-time WSL or macOS setup for tools/witness/ui-controls.mjs: a Playwright headless Chromium kept
# outside the repo, in ~/gormlin-witness-tools (override with WITNESS_TOOLS). Idempotent.
set -eu
tools=${WITNESS_TOOLS:-$HOME/gormlin-witness-tools}
xvfb='Xvfb xwininfo'
[ "$(uname -s)" != Darwin ] || xvfb= # a Mac's app draws on the logged-in desktop
for t in node npm $xvfb pgrep pkill; do
    command -v "$t" >/dev/null 2>&1 || { printf 'missing %s (Ubuntu: sudo apt install nodejs npm xvfb x11-utils procps)\n' "$t" >&2; exit 1; }
done
mkdir -p "$tools"
cd "$tools"
[ -f package.json ] || npm init -y >/dev/null
npm ls playwright-core >/dev/null 2>&1 || npm i playwright-core
npx playwright-core install chromium
printf 'ready: %s\n' "$tools"
