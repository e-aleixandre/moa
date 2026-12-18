#!/usr/bin/env bash
# Stop: only this run's successful file edits count, even after a commit.
# Older agents lack the result map; like a missing jq, fail open.
command -v jq >/dev/null || exit 0
jq -e '
  .session_role != "subagent" and
  ((.last_assistant_text // "") | test("\\A(blocked|bloqueado|bloqueada):[ \\t]*\\S"; "i") | not) and
  any((.verified_by_extension // {}) | to_entries[];
      .value == false and (.key | test("^\\.(go|jsx|js|css|sh)$")))
' >/dev/null || exit 0

echo 'Run verify after your last code edit and fix failing checks. If genuinely blocked, start your report with "Blocked: " and explain why.' >&2
exit 2
