---
id: 43
title: "ADR-022 follow-ups: the persistent sessionlog source"
state: open
labels: []
created: 2026-09-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #43 ADR-022 follow-ups: the persistent sessionlog source

**The checkpoint half is DONE (2026-09-13).** `olcSpCheckpoint` now converges on
every reconcile alongside `olcSpSessionlog`, off a single search of the syncprov
overlay; the `planSessionlog` seam did generalize, as `planOverlayAttr`. See the
R4-debt entry above.

**The source half is DONE (2026-10-15, ADR-034)** —
`spec.replication.syncprovSessionlogSource: Accesslog`, opt-in and startup-only. *(Since ADR-056,
2026-12-10, the journal is the only source, set at every pod start.)*
ADR-022's reservation (it reads the journal, the one artifact purged or
contaminated in exactly the scenarios a persistent log would pay for) is why it
is opt-in rather than defaulted, and it still stands as a reservation: a
consumer whose cookie predates the purge still takes a full refresh.

Still open from this entry: the measurement — what sourcing the log actually
costs against an in-memory baseline, under the usual gate.

---
