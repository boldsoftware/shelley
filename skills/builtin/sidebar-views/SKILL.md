---
name: sidebar-views
description: "Use to make or change the user's exehome sidebar: views (its tabs) that filter, group or arrange their conversations and VMs, boards, pages and dashboards."
when: exe.dev
profiles: Assistant
---

A sidebar view is Python, `view(d)` returning sections, that the user's browser runs on their conversations and VMs. Its reference is the file of helpers views run with, served by the user's exehome, so it is always the current one. Read all of it before writing a view; don't write one from memory.

```bash
# exehome on this VM (its loopback API), else exe.dev/sudo (views are this VM's Shelley's defaults)
if curl -sf localhost:8000/api/views | jq -e .order >/dev/null; then B=http://localhost:8000; else B=https://exe.dev/sudo; fi
mkdir -p ~/sidebar-views && cd ~/sidebar-views
curl -sf $B/sidebar-views.py -o sidebar-views.py && sed '/^"""$/q' sidebar-views.py   # the reference
curl -sf $B/views/vms.py; curl -sf $B/views/agents.py   # the built-in views, to start from
```

Then, for each view:

1. Write it (`ID.py`). Use the id you were given; for a new one, pick a short one (`by-vm`).
2. `python3 sidebar-views.py ID.py [DATA.json]` runs it, and `page(d)`, on sample data and prints the sections or the error. Fix it until it runs with no warnings and the sections look right. (If it prints nothing, that exehome predates this: skip the step.)
3. Save it as the reference says for this mode, then poll its `last_run` as it says (that needs exehome open in the user's browser). If it has an error, fix and save again.
4. Tell the user briefly what the view shows (from `last_run`: section titles and counts).
