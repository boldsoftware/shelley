---
name: exe-vm-conversations
description: "Use to find, recall, start or continue the user's Shelley conversations on their other exe.dev VMs."
when: exe-dev-integration
profiles: Assistant
---

With `EXE` set to the exe-dev integration's URL (see `<exe_dev_integrations>`):

```bash
# Running VMs
curl -s -X POST $EXE/exec -d 'ls --json' | jq -r '.vms[] | select(.status=="running") | .vm_name'

# Per VM, a 5-minute token
T=$(curl -s -X POST $EXE/http-token/VM); TOK=$(echo "$T" | jq -r .token); SH=$(echo "$T" | jq -r .shelley_url)
s() { curl -s -H "X-Exedev-Authorization: Bearer $TOK" "$SH$1"; }

# Recent conversations
s '/api/conversations?limit=20' | jq -r '.[] | "\(.updated_at) \(.conversation_id) \(.slug)"'

# Full-text search (URL-encode WORDS; same jq)
s '/api/conversations?q=WORDS&search_content=true&limit=20'

# Start one (cwd optional; model optional)
jq -n --arg m "MESSAGE" --arg d /home/exedev/REPO '{message: $m, cwd: $d}' |
  curl -s -H "X-Exedev-Authorization: Bearer $TOK" -H 'Content-Type: application/json' -d @- "$SH/api/conversations/new" | jq -r .conversation_id

# Continue one
jq -n --arg m "MESSAGE" '{message: $m}' |
  curl -s -H "X-Exedev-Authorization: Bearer $TOK" -H 'Content-Type: application/json' -d @- "$SH/api/conversation/ID/chat"

# One conversation's text
s /api/conversation/ID | jq -r '.messages[] | select(.type=="user" or .type=="agent") | .type as $t | .llm_data | fromjson | .Content[]? | select(.Type==2 and (.Text // "") != "") | "\($t): \(.Text[:500])"'
```

Start and continue conversations this way, not with ssh and `shelley client`:
the token speaks as the user, so the conversation is theirs and shows in their
lists, also on VMs shared with them.

Check a few VMs in parallel and skip ones that fail. Link a conversation as
`$SH/c/SLUG` (a new one gets its slug a few seconds after it starts).
