---
id: 94
title: "The write endpoint can miss a slot when a remote peer is slow to answer"
state: open
labels: []
created: 2026-12-05
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #94 The write endpoint can miss a slot when a remote peer is slow to answer

Seen 2026-12-05 on a full mesh run (`write_rotation_test.go`, "never names the
pod whose purge phase is current"). The SlapdCluster reconcile that repoints
`<cluster>-write` at a slot boundary also queries every remote peer's
`contextCSN`. Two site-3 addresses failed to dial and each took its timeout,
so the reconcile that repointed at 19:00:34 for slot 1 ran until 19:01:04.
The repoint due at 19:00:40 never happened: the next one already belonged to
slot 0, and for the whole of slot 2 the endpoint named the pod purging.

The rotation's timing is coupled to the slowest remote peer. ADR-037 promises
the writer is never the purging pod, and the promise holds only while every
reconcile finishes within a slot. Directions, none taken: repoint before the
CSN monitoring in the same pass, or give the repoint a requeue of its own that
the monitoring cannot delay. Experimental feature (ADR-039 tier 2), so not a
merge blocker; the gate (ADR-036) is not involved.
