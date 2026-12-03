---
name: exe-vm-conversations
description: "Use to find or recall the user's work on their other exe.dev VMs: recent, matching, or specific Shelley conversations."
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

# One conversation's text
s /api/conversation/ID | jq -r '.messages[] | select(.type=="user" or .type=="agent") | .type as $t | .llm_data | fromjson | .Content[]? | select(.Type==2 and (.Text // "") != "") | "\($t): \(.Text[:500])"'
```

Check a few VMs in parallel and skip ones that fail. Link a conversation as `$SH/c/SLUG`.
