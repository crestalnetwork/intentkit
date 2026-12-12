#!/bin/sh
# Runs the Playwright suite in the official Playwright image, as CI does; it
# renders the baselines under e2e/__screenshots__/linux. Arguments go to
# `playwright test`, e.g. `--update-snapshots=all`. Linux node_modules live in
# a Docker volume so the host install is left alone. The container runs as
# root, so on Linux hosts the files it writes are owned by root.
#
# It runs at the host's architecture: Chromium crashes under amd64 emulation
# on Apple silicon. CI renders on amd64; if its result ever differs, refresh
# the baselines from the E2E workflow's "update" run instead.
set -e
cd "$(dirname "$0")/.."
# The image must match the locked @playwright/test (pinned exactly).
version=$(node -p 'require("./package-lock.json").packages["node_modules/@playwright/test"].version')
name=$(node -p 'require("./package.json").name')
# Explicit, or Docker reuses a cached image of another architecture.
case "$(uname -m)" in
  arm64 | aarch64) platform=linux/arm64 ;;
  *) platform=linux/amd64 ;;
esac
exec docker run --rm --platform "$platform" --ipc=host --ulimit core=0 \
  -v "$PWD":/work \
  -v "$name-e2e-node-modules":/work/node_modules \
  -v /work/.next \
  -w /work \
  "mcr.microsoft.com/playwright:v$version-noble" \
  sh -c '
    # Reinstall only when the lockfile changed since the last run.
    lock=$(sha256sum package-lock.json)
    if [ "$(cat node_modules/.e2e-lock 2>/dev/null)" != "$lock" ]; then
      npm ci --no-audit --no-fund --loglevel=error
      echo "$lock" > node_modules/.e2e-lock
    fi
    npx playwright test "$@"
  ' -- "$@"
