---
id: 47
title: "`kubectl rollout status` returns before readiness on slaptain StatefulSets"
state: open
labels: []
created: 2026-09-12
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #47 `kubectl rollout status` returns before readiness on slaptain StatefulSets

Observed during the v0.1.0 demo rehearsal: `kubectl rollout status
statefulset/slapd` completes in ~0.1 s with "partitioned roll out complete"
while the pod is still ContainerCreating — the documented wait gates were
decorative. The controller sets no `updateStrategy` explicitly, so the
partition involved is API-server defaulting; whether kubectl's partitioned
branch (which checks `updatedReplicas`, never readiness) should trigger on a
defaulted partition of 0 needs root-causing before blaming anyone. Fix
Discipline applies: reproduce, read the kubectl branch condition, then decide
whether the operator should set an explicit strategy or the docs should simply
never use `rollout status` as a readiness gate (the demo now waits on
`status.readyReplicas`, which cannot lie).

## 2026-09-16: `readyReplicas` *can* lie, and did

The parenthesis above is wrong: the slapd container has no probes at all, so
`status.readyReplicas` is no more trustworthy than `rollout status` was.
Promoted to its own entry — see "The slapd container has no `readinessProbe`"
below.

---
