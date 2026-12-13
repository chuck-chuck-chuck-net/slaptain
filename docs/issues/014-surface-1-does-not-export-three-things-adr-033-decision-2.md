---
id: 14
title: "Surface 1 does not export three things ADR-033 decision 2 says it does"
state: open
labels: []
created: 2026-10-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #14 Surface 1 does not export three things ADR-033 decision 2 says it does

Decision 2 names `status.restore.phase`, `SourceConverged` and
`SourceSuffixHealthy` among the CR-state quantities kube-state-metrics exports.
It exports none of them.

`monitoring/kube-state-metrics-values.yaml` declares two
`groupVersionKind` resources, `SlapdCluster` and `SlapdDatabase`. `SlapdBackup`
is not among them, and `SourceConverged` / `SourceSuffixHealthy` are
**SlapdBackup** conditions — so they have no series at all. Confirmed against
the live Prometheus: the whole `slaptain_database_condition` family carries only

```
['DataPresent', 'Ready', 'SyncreplStanzasReady', 'TunablesConverged']
```

`status.restore.phase` is a `SlapdCluster` field and so is reachable, but no
metric is declared for it either — the config exports `phase`, not the restore
sub-phase.

**Why it matters more than a missing gauge.** ADR-033's whole architecture is
that a quantity belongs to exactly one surface, and Surface 2 deliberately does
**not** export these three *because decision 2 assigned them to Surface 1*. The
restore sub-phase in particular was explicitly withdrawn from Surface 2 on that
basis (2026-10-07 amendment). So right now they are exported by neither surface,
and the gap is invisible precisely because each side can point at the other.

**Fix shape:** both are config-only and blocked by nothing. Add `SlapdBackup`
(and `SlapdScheduledBackup`, `SlapdRestore`) to the CRS resource list — the RBAC
`extraRules` in that same file already grant list/watch on all of them, so only
the metric declarations are missing — and declare a metric for
`status.restore.phase`. The kinds were granted and then never used, which is
itself the tell.

**Found 2026-10-07** while amending ADR-033: the agent reading decision 2 against
the shipped config noticed the inventory did not match. No ADR change is needed —
decision 2 is right about where these belong; the config simply never caught up.

---
