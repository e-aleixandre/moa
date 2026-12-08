#!/usr/bin/env bash
# Stop: a run that edited Go or JSX files runs verify before it finishes.
command -v jq >/dev/null || exit 0
payload=$(cat)
# A subagent shares its parent's tree; the parent runs verify on the result.
[ "$(jq -r '.session_role // ""' <<<"$payload")" = subagent ] && exit 0
tools=$(jq -r '.tools_used[]?' <<<"$payload" 2>/dev/null) || exit 0
grep -qxE 'edit|write|multiedit|apply_patch' <<<"$tools" || exit 0
grep -qx verify <<<"$tools" && exit 0
[ -n "$(git status --porcelain -- '*.go' '*.jsx' 2>/dev/null)" ] || exit 0
echo "You changed .go/.jsx files in this run without running verify. Run the verify tool and fix what fails before finishing." >&2
exit 2
