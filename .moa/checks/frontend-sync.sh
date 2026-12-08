#!/usr/bin/env bash
# frontend-sync: the versioned bundle in pkg/serve/static must be what the
# frontend sources build to. Fast no-op unless the sources that feed the
# bundle changed on this branch or in the working tree; then it rebuilds (as
# CI does) and fails if the bundle moved. A stale bundle is left rebuilt, so
# the fix is to commit it with the change.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

fe=pkg/serve/frontend
sources=("$fe/src" "$fe/esbuild.mjs" "$fe/package.json" "$fe/package-lock.json")

base=$(git merge-base HEAD origin/main 2>/dev/null || git rev-parse HEAD)
if git diff --quiet "$base" -- "${sources[@]}" &&
  [ -z "$(git ls-files --others --exclude-standard -- "${sources[@]}")" ]; then
  echo "frontend-sync: frontend sources unchanged since $(git rev-parse --short "$base")"
  exit 0
fi

if [ ! -d "$fe/node_modules" ]; then
  echo "frontend-sync: frontend sources changed; run 'npm ci' in $fe, then verify again" >&2
  exit 1
fi

fingerprint() {
  find pkg/serve/static -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum
}

before=$(fingerprint)
(cd "$fe" && npm run --silent build >/dev/null)
after=$(fingerprint)

if [ "$before" != "$after" ]; then
  echo "frontend-sync: pkg/serve/static was stale and has been rebuilt; commit it with the frontend change:" >&2
  git status --short -- pkg/serve/static >&2
  exit 1
fi
echo "frontend-sync: bundle matches the frontend sources"
