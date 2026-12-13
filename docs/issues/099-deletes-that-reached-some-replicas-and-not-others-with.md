---
id: 99
title: "Deletes that reached some replicas and not others, with matching `contextCSN` (seen once)"
state: open
labels: []
created: 2026-12-12
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #99 Deletes that reached some replicas and not others, with matching `contextCSN` (seen once)

**Observed 2026-12-11** on a three-site mesh, after a full e2e cycle. The
refill spec had written 5,001 entries on one pod and deleted all of them
through the client Service; every delete was accepted. Afterwards the pods
held different numbers of those entries: 852, 852, 852 at one site; 851, 21,
1,149 at another; 852, 0, 994 at the third. All were written by one serverID,
and every pod reported the same `contextCSN` for it, so no CSN check saw the
difference (`ReplicationConverged` stayed True).

**Not reproduced.** A control under the same lab conditions (1,000 entries
added on one pod, deleted on another, that pod restarted at once) left every
pod at 0 within 70 s. Two later full cycles ran the spec with a check that
counts its prefix on every pod after cleanup; both found every delete
everywhere.

**Cause unknown.** Every read-write pod had been rebuilt or rolled during the
cycle, and the journals no longer reached back to the deletes. One candidate,
untested: a pod rebuilt by a full refresh from a provider whose `contextCSN`
for that serverID had already moved past deletes it had not yet applied
(changes reaching it out of order by another path), so the deletes were never
sent to the rebuilt pod.

**Detector.** `refill_interrupted_test.go` now fails its cleanup with
"replication divergence after delete", naming each pod, its leftover count,
the serverIDs of the leftovers and its `contextCSN`. A failure there is this
entry recurring: keep the cluster, take `slctl debug-dump` on every site
before anything is rebuilt, and record the occurrence here.
