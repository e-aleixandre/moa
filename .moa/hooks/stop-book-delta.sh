#!/usr/bin/env bash
# Stop: a working session of a codebase with an owner ends its final message
# with "## Book delta", which the owner reads to keep the book current.
command -v jq >/dev/null || exit 0
payload=$(cat)
[ "$(jq -r '.session_role // ""' <<<"$payload")" = session ] || exit 0
[ "$(jq -r '.has_project_owner // false' <<<"$payload")" = true ] || exit 0
jq -r '.last_assistant_text // ""' <<<"$payload" | grep -q '^## Book delta' && exit 0
echo "Your final message is the report the owner receives, and it only reads the last one. Rewrite your complete final message (keep the summary and results you just gave) and end it with a '## Book delta' section: one bullet per changed book file, or '- none'." >&2
exit 2
