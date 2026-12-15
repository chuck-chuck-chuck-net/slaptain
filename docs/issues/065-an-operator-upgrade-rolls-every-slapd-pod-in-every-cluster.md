---
id: 65
title: "An operator upgrade rolls every slapd pod in every cluster it manages"
state: closed
labels: []
milestone: "first production deployment"
created: 2026-09-28
closed: 2026-12-15
resolution: "built: ADR-059 (PR #85)"
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #65 An operator upgrade rolls every slapd pod in every cluster it manages

When `spec.images` is unset — the documented, recommended shape — both
data-plane images resolve from the operator's own reference:
`defaultDataPlaneRepo(r.OperatorImage, "slapd"|"slapd-init")` for the repository
and `r.DefaultImageTag` (the `OPERATOR_IMAGE_TAG` env, injected by the chart
from `Chart.AppVersion`) for the tag. So upgrading the operator rewrites the
`slapd` and `slapd-init` image strings in **every pod template of every
StatefulSet of every SlapdCluster it manages**, read-only fleets included, and
the StatefulSet controller rolls all of them.

The *defaulting* is deliberate and good (CloudNativePG's pattern, described in
CLAUDE.md): operand images track the operator's version instead of drifting. The
**consequence** is stated nowhere. `helm upgrade slaptain` is, today, a rolling
restart of every directory in the cluster, and nothing in the docs says so.

**Found by accident, 2026-09-28:** it masked the first verification of the
`LDAP_REPLICAS` fix — scaling right after an operator redeploy rolled everything
and looked like the fix had failed. The giveaway was `slapd-readonly-0` rolling
too, which `LDAP_REPLICAS` could not explain because it was never set on RO
pods. Anyone testing pod-template churn must let the operator settle first; that
is now recorded in `docs/reconcile-loop-fixes.md`.

**Why this is heavier here than for a single-site database operator.** The pods
keep their PVCs, so there is no refresh storm (ADR-021 is not in play). What
*is* in play is ADR-016: every replaced pod invalidates the syncrepl addresses
each remote site holds for it, measured at 130-268 s of cross-site outage per
event. An operator upgrade on a three-site mesh therefore produces one
rediscovery window per pod per site — with **none** of the gating ADR-023
specifies for precisely this operation (proceed only while `minAvailable`
*current* copies survive; wait for `ReplicationConverged`; wait for peer
rediscovery to settle). The StatefulSet controller's own gate is pod Readiness,
and Readiness means slapd answers LDAP (ADR-030's exec probe), not that the pod
has converged with its peers, so this roll can still outrun convergence.
(Corrected 2026-12-13: this text predated ADR-030 and said the slapd container
had no readiness probe.)

**Wanted:** a decision, then documentation to match it. Three candidates:

1. **State it and leave it.** Cheapest. Document that an operator upgrade rolls
   the fleet, and recommend pinning `spec.images` on mesh deployments so
   data-plane upgrades become a separate, deliberate act. Cost: pinned images
   drift from the operator, which is the property the defaulting exists to
   provide, and ADR-021's dual-image rules make "always pin both or neither" a
   trap someone will step in.
2. **Default at creation only.** Resolve the tag when the StatefulSet is first
   written and leave whatever is there afterwards. Keeps first-run convenience,
   removes the surprise — and removes the upgrade-tracking property entirely,
   silently, which is worse than either explicit choice.
3. **Sequence it.** Reuse the ADR-023 gates for an operator-initiated roll:
   ordinal at a time, gated on convergence and peer rediscovery. Correct and the
   most work; note the machinery already has to exist for ADR-023 anyway, so the
   marginal cost is the trigger and the bookkeeping, not the state machine.

Whichever wins, the demo and `docs/DEVELOPMENT.md` should stop implying that
`make operator-helm-install` is a control-plane-only operation.

---

## Decision proposed (2026-12-14)

ADR-059 (Proposed): an operator upgrade restarts no slapd pod. With
`spec.images` unset the operator keeps the images a cluster's StatefulSet
already runs, and Jobs and later StatefulSets take the same. A release that
needs new data-plane images or a different pod template raises a data-plane
epoch, recorded as an annotation on each StatefulSet, and rolls each cluster
once, with an `UPGRADING.md` entry; every other release renders byte-identical
templates, guarded by a golden test. ADR-058's release is the first raise.

