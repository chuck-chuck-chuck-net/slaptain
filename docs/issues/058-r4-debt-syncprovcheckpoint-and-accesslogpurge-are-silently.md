---
id: 58
title: "R4 debt: syncprovCheckpoint and accesslogPurge are silently write-once; purge has no default"
state: closed
closed: 2026-09-13
resolution: "DONE (2026-09-13)"
labels: []
created: 2026-09-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #58 R4 debt: syncprovCheckpoint and accesslogPurge are silently write-once; purge has no default

Both now converge on every reconcile through a shared pure planner
(`planOverlayAttr`, generalising `planSessionlog`) plus a thin LDAP executor, on
both the syncprov and the accesslog overlay. `accesslogPurge` gained the R5
default `"7+00:00 1+00:00"` (7-day window, daily sweep) with `"none"` as the
explicit opt-out sentinel, consistent with `keepalive`.

Both attributes were put through the live-modifiability probe first — the
precondition ADR-024's amendments made mandatory for this class — and both
**passed**: replace and delete, each instantaneous, the pod still serving and
still accepting data writes afterwards, zero restarts. So no R2/R3 downgrade was
needed and ADR-024 needed no further amendment; the probe confirmed the class
rather than refuting it.
