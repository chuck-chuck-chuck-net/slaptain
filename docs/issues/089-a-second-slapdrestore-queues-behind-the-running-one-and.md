---
id: 89
title: "A second `SlapdRestore` queues behind the running one and then rolls back data nobody chose"
state: open
labels: []
created: 2026-11-29
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #89 A second `SlapdRestore` queues behind the running one and then rolls back data nobody chose

Reported by Dominik, 2026-11-29, while designing soliton's in-place restore (its ADR-021 decides the opposite: refuse, don't queue).

**What happens** (*source-confirmed*, `operator/internal/controller/slapdcluster_restore.go`, `maybeStartRequestedRestore`; documented in `docs/BACKUP.md`, "In-place restore"): only one restore runs per cluster. Further `SlapdRestore`s, or a `bootstrapFrom`, "stay Pending until the current one clears and a later reconcile picks the next-oldest".

**Why that is wrong:** a restore is a decision taken against the data as its author saw it. A queued one runs later against the state the first restore produced, which its author never saw. Two people each rolling back to a different backup (an incident handled twice, a retried manifest, a GitOps re-apply) end with the **second** artifact live, silently: both report `Completed`. A queued restore can also start long after it was asked for, when nobody is watching.

**Proposed fix:** refuse instead of queueing. A `SlapdRestore` created while another restore (or a `bootstrapFrom`) is active for the cluster goes terminal at once, `Failed` with "another restore is running: <name>". It never starts, and nothing is touched. Whoever still wants it creates a new one after looking at the result of the first. The refusal is decided at pick-up, so ordering by creation time no longer matters.

**Done when:** an e2e spec creates two `SlapdRestore`s back to back; the first completes, the second ends `Failed` with the reason, and the directory holds the first one's artifact. `docs/BACKUP.md` says "refused" instead of "queue".

---
