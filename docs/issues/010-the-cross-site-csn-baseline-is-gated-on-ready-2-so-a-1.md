---
id: 10
title: "The cross-site CSN baseline is gated on `ready >= 2`, so a 1-replica cluster reads PartiallyVerified forever"
state: open
labels: []
created: 2026-10-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #10 The cross-site CSN baseline is gated on `ready >= 2`, so a 1-replica cluster reads PartiallyVerified forever

`slapdcluster_controller.go:383`:

```go
if sc.Spec.Replication.Enabled && ready >= 2 && len(dbInfos) > 0 {
    localNewest = r.checkLocalCSNConvergence(ctx, sc, dbInfos)
}
```

Two pods are needed to judge local *divergence*. They are **not** needed to hold
a *baseline* for cross-site comparison — one pod's newest contextCSN is a
perfectly good operand. But one gate serves both purposes, so a single-replica
cluster never gets a `localNewest` at all.

Before the 2026-10-06 fix that meant "peer check skipped" (and the bare
`connected: false` that entry describes). After it, every external peer at such a
site reads `PartiallyVerified` with every database named, permanently. Strictly
more honest than before and it fails in the safe direction — but it is permanent
yellow for topologies that are not broken:

- the ADR-011 hot-migration shape, which is single-replica by design;
- any `consumer-only` site (ADR-010);
- any cluster scaled to 1.

**Fix shape:** split the gate. The divergence verdict keeps `ready >= 2`; the
baseline needs only `ready >= 1`. That changes what `ReplicationConverged` is
written on a 1-replica cluster, which no committed test covers, so it wants its
own red — which is why it was left out of the fix rather than folded in.

**Found 2026-10-06** by the implementer of that fix, reported rather than taken.

---
