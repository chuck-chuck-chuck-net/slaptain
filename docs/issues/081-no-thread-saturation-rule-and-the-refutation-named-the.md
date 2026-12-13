---
id: 81
title: "No thread-saturation rule, and the refutation named the wrong metric"
state: open
labels: []
created: 2026-10-25
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #81 No thread-saturation rule, and the refutation named the wrong metric

`monitoring/prometheus-rules.yaml` records, correctly:

> No thread-saturation rule. `cn=Pending,cn=Threads > 0` sustained was the
> proposed signal, and live it read Pending > 0 with only 2-9 of 16 threads
> active: Pending counts queued operations, not exhausted workers, so it cannot
> say "every thread is busy".

That refutes `Pending > 0`. It does not refute `Active == Max`, which is the
saturation signal — and `docs/MONITORING.md` **already says so in prose**:
*"Saturation is a queue that grows while Active sits at Max."* We export both
`openldap_threads_active` and `openldap_threads_max`. We have the metrics, we
have the correct formulation written down, and there is no rule.

The 2026-10-25 run is exactly that shape: 16 of 16 active with pending climbing
to 16,577, sustained, on a pod that was neither CPU- nor I/O-bound.

This is ADR-039's own rule — *a refutation names what it tested* — biting for
the third time, after ADR-037's seventeenth amendment and the ~75 % scoping
question above. The pattern each time: a measurement refutes one formulation
and gets filed as refuting the phenomenon.

## Shape of a fix (not written)

- Rule on `openldap_threads_active / openldap_threads_max` at 1 sustained,
  with `openldap_threads_pending` rising, over a window longer than a purge.
- Red first: a promtool test with a series at Active == Max, and a second at
  Pending > 0 with Active well below Max that must **not** fire — the case the
  original note correctly rejected.
