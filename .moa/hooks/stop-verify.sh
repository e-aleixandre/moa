#!/usr/bin/env bash
# Stop: a run that edited Go or JSX files runs verify before it finishes.
command -v jq >/dev/null || exit 0
tools=$(jq -r '.tools_used[]?' 2>/dev/null) || exit 0
grep -qxE 'edit|write|multiedit|apply_patch' <<<"$tools" || exit 0
grep -qx verify <<<"$tools" && exit 0
[ -n "$(git status --porcelain -- '*.go' '*.jsx' 2>/dev/null)" ] || exit 0
echo "You changed .go/.jsx files in this run without running verify. Run the verify tool and fix what fails before finishing." >&2
exit 2
