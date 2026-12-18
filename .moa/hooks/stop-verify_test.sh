#!/usr/bin/env bash
# Run with bash .moa/hooks/stop-verify_test.sh (requires jq).
set -eu
command -v jq >/dev/null
hook="$(dirname "$0")/stop-verify.sh"
bash_bin=$(command -v bash)
count=0
check() {
  local name=$1 want=$2 input=$3 status=0 feedback
  feedback=$("$bash_bin" "$hook" <<<"$input" 2>&1) || status=$?
  if [[ $status != "$want" || ($want == 2 && $feedback != *'Run verify'*) || ($want == 0 && -n $feedback) ]]; then
    echo "FAIL $name: expected $want, got $status: $feedback" >&2
    exit 1
  fi
  count=$((count + 1))
}

check 'no verify' 2 '{"tools_used":["edit"],"verified_by_extension":{".go":false}}'
check 'failed verify' 2 '{"tools_used":["edit","verify"],"verified_by_extension":{".jsx":false}}'
check 'stale verify' 2 '{"tools_used":["write","verify","edit"],"verified_by_extension":{".go":true,".js":false}}'
check 'green' 0 '{"tools_used":["edit","verify"],"verified_by_extension":{".go":true}}'
check 'subagent' 0 '{"session_role":"subagent","verified_by_extension":{".css":false}}'
check 'no edits' 0 '{"verified_by_extension":{}}'
check 'docs only' 0 '{"tools_used":["edit"],"verified_by_extension":{".md":false}}'
check 'docs after green' 0 '{"verified_by_extension":{".go":true,".md":false}}'
check 'css' 2 '{"verified_by_extension":{".css":false}}'
check 'shell' 2 '{"verified_by_extension":{".sh":false}}'
check 'blocker' 0 '{"verified_by_extension":{".sh":false},"last_assistant_text":"Blocked: missing SDK"}'
check 'bloqueo' 0 '{"verified_by_extension":{".sh":false},"last_assistant_text":"Bloqueado: sin permisos"}'
check 'no explanation' 2 '{"verified_by_extension":{".sh":false},"last_assistant_text":"Blocked:  "}'
check 'quoted blocker' 2 '{"verified_by_extension":{".js":false},"last_assistant_text":"Done.\nBlocked: example"}'
check 'legacy payload' 0 '{"tools_used":["edit"]}'
PATH=/nonexistent check 'missing jq' 0 '{"verified_by_extension":{".go":false}}'
echo "stop-verify: $count passed"
