#!/usr/bin/env bash
# Everything from nothing: a new lab, then every picture to public/shots/.
# For the throwaway Linux machine that demo/up.sh wants, with Node as well.
# SETTLE is the seconds between the two, so that charts have something to show
# and not everything happened just now.
set -euo pipefail
cd "$(dirname "$0")/.."

started=$(date +%s)
demo/down.sh
demo/up.sh
npm ci --no-audit --no-fund
npx playwright install --with-deps chromium
echo "demo: the lab took $(($(date +%s) - started)) s; let it run for ${SETTLE:-300} s"
sleep "${SETTLE:-300}"
pictures=$(date +%s)
npm run shots
echo "demo: the pictures took $(($(date +%s) - pictures)) s, everything $(($(date +%s) - started)) s"
