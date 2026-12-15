---
id: 114
title: "A restore whose preflight failed wedges the cluster when its request is deleted"
state: open
labels: [kind::bug, area::operator]
created: 2026-12-15
source: "#109 milestone 1 e2e, 2026-12-15"
---

# #114 A restore whose preflight failed wedges the cluster when its request is deleted

Observed while building #109's set verification, not root-caused.

A restore whose preflight fails (for example a damaged backup part) holds the
cluster in its Preflight phase. Deleting the SlapdRestore, or the
SlapdDatabase carrying `bootstrapFrom`, then leaves the cluster in Preflight
instead of releasing it; repairing the source and letting the same restore
finish is the only way out seen so far. The e2e works around it by repairing
the part, and keeps the glue-suffix spec last.

Done: the mechanism demonstrated, a deleted restore releasing the cluster, and
an e2e that deletes a restore whose preflight failed.
