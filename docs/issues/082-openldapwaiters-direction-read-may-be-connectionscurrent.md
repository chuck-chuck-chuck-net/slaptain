---
id: 82
title: "`openldap_waiters{direction=\"read\"}` may be `connections_current` renamed"
state: open
labels: []
created: 2026-10-25
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #82 `openldap_waiters{direction="read"}` may be `connections_current` renamed

Reported 2026-10-25: `direction="read"` tracks `openldap_connections_current`
sample for sample, because every idle open connection sits in the event loop
waiting to be read. `direction="write"` stayed at 0 through a sweep peaking at
278k ops/s.

If that holds, we export one quantity twice, which ADR-033 forbids ("No
quantity is exported twice; the one sanctioned overlap is `up`"), under a name
that reads as contention. `docs/MONITORING.md` documents the family and the
dashboard graphs it in the collapsed "Threads and waiters" panel, where a
reader will take it for queue depth.

## Shape of a fix (not written)

- Confirm by our own route first: graph
  `openldap_waiters{direction="read"} - openldap_connections_current` over a
  run. Flat zero settles it; this is a reading, so it wants a second instrument
  rather than a mutation.
- If confirmed, **keep the metric** — it is a faithful reading of
  `cn=Read,cn=Waiters` — and fix what claims it means: say in
  `docs/MONITORING.md` that read waiters are open connections, and drop it from
  the panel that implies otherwise. Only `direction="write"` carries contention.
