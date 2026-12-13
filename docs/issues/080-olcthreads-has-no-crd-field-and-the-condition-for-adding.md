---
id: 80
title: "`olcThreads` has no CRD field, and the condition for adding one is now met"
state: open
labels: []
created: 2026-10-25
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #80 `olcThreads` has no CRD field, and the condition for adding one is now met

`spec.tuning.toolThreads` is `olcToolThreads`, which only slapadd and slapindex
read. The **runtime worker pool**, `olcThreads`, is neither set nor exposed, so
the single directive that sets per-pod throughput cannot be expressed through
the operator's API. Changing it means hand-editing `cn=config`, outside the
operator, subject to whatever it reconciles and whatever the init container
converges at pod start.

That omission was deliberate and conditional. `slapdcluster_types.go` (above
`SlapdTuningConfig`), `docs/TUNING.md` and this file all say the same thing:

> upstream's defaults are defensible, the reference production platform leaves
> them alone too, and a thread count we cannot measure is a knob we would be
> guessing at. They stay recorded in `docs/BACKLOG.md` as escape hatches to add
> **when a measurement asks for one**.

**A measurement now asks for one.** Measured 2026-10-25 against a 3 read-write
+ 3 read-only cluster (one platform, figures not transferable):

| read targets | total | per pod |
|---|---|---|
| 4 pods (2 rw + 2 ro) | 276k ops/s | 69k |
| 3 pods (the providers) | 220k ops/s | 73k |
| 3 pods (the consumers) | 224k ops/s | 75k |

One ceiling per pod across three cluster shapes, with
`openldap_threads_active` at 16 of 16 on every pod, `openldap_threads_pending`
climbing to 16,577, and ~7.8 container cores used on nodes with far more. Not
CPU-bound, not I/O-bound, not write-contended — out of worker threads at
OpenLDAP's default `olcThreads 16`, which is independent of the machine the pod
lands on.

The providers-vs-consumers row is the one that rules out the alternative
explanation: moving every read off the providers onto dedicated consumers
removes all write, replication-replay and accesslog work from the read path and
changed throughput by 2 %.

**What it costs to not have it.** "How do we add read capacity" has exactly one
answer today: more consumers — a PVC, a pod, and a full syncrepl refresh
measured in hours for a large DIT. With `olcThreads` reachable it has two, and
the second is a restart. On large nodes the second is often right.

It also distorts how the read path is reasoned about: per-pod read capacity
looks like a hardware property and is not. Spreading reads over more pods
multiplies a default while the nodes idle.

## Shape of a fix (not written)

- **Determine the placement class first, empirically, before any field
  exists.** This family once looked as if it had two directives that hang slapd
  on a live `ldapmodify` (`olcIdleTimeout`, `olcWriteTimeout`); re-measured,
  neither does, and the hang was the pause freeze (ADR-024 amendment of
  2026-12-10). Test `olcThreads` against a live pod, idle and under load, then
  pick ADR-024 R1 (converged) or R2 (bootstrap-time). Offering a field the operator
  cannot honour is what ADR-024 R4 forbids.
- Then `spec.tuning.threads`, with **no default and no recommended value** —
  the `leadTime` precedent. Unset means slapd's 16.
- **Do not quote slapload's old `olcThreads` table** (16 → 16,350 ops/s, 64 →
  41,362, 128 → ~37,900). Those were taken before its uid index existed, when
  every search was a full scan and 16 threads pinned 16.0 cores. Indexed, the
  same 16 threads occupy 7.8 cores and wait on something other than CPU. The
  mechanism transfers; the values do not, and the old optimum was found in a
  regime that no longer exists.
- Red first: a unit assertion that the rendered `cn=config` carries the
  requested value, and a live check that a pod which started with it serves
  normally.
