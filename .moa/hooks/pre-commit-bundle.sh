#!/usr/bin/env bash
# PreToolUse(bash): a commit that changes the frontend sources must carry the
# rebuilt bundle (pkg/serve/static is versioned and embedded in the binary).
# Sees what is staged when the command runs: a `git add … && git commit` in the
# same command is checked by CI instead.
command -v jq >/dev/null || exit 0
payload=$(cat)
cmd=$(jq -r '.tool_input.command // ""' <<<"$payload")
grep -Eq '(^|[;&|({[:space:]])git([[:space:]]+-[^[:space:]]+([[:space:]]+[^-[:space:]][^[:space:]]*)?)*[[:space:]]+commit([[:space:]]|$)' <<<"$cmd" || exit 0

dir=$(jq -r '.tool_input.cwd // ""' <<<"$payload")
if [ -n "$dir" ]; then cd "$dir" 2>/dev/null || exit 0; fi
git rev-parse --git-dir >/dev/null 2>&1 || exit 0

fe=pkg/serve/frontend
# Tests never reach the bundle, and a dependency bump often leaves it as is:
# frontend-sync in verify rebuilds to tell.
changed=$(git diff --cached --name-only -- "$fe/src" "$fe/esbuild.mjs" ':(exclude)*.test.*')
[ -n "$changed" ] || exit 0
git diff --cached --quiet -- pkg/serve/static || exit 0
echo "This commit changes the frontend sources but not pkg/serve/static. Rebuild (cd $fe && npm run build), then 'git add -A pkg/serve/static' and commit both together." >&2
exit 2
