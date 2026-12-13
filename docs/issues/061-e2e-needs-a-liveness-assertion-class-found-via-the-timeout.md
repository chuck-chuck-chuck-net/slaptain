---
id: 61
title: "e2e needs a liveness assertion class (found via the timeout= freeze)"
state: open
labels: []
created: 2026-09-14
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #61 e2e needs a liveness assertion class (found via the timeout= freeze)

The suite asserts end states through Eventually with generous budgets, so a
self-resolving full-server freeze passes green: the timeout= regression's three
~299 s silence gaps per convergence pass — etime≈300 sitting right there in the
logs — tripped nothing, and was found by a human noticing silence in a manual
run. Wanted: assertions that bound liveness during convergence — operator LDAP
op etimes under a threshold, and/or a probe writer asserting no
all-pods-silent gap longer than N seconds during setup/convergence. Cheap
first cut: parse etime from slapd stats logs in the tunables spec.

## 2026-09-15: the first instance landed, from the opposite direction

The restore specs now wait on **progress**, not on a deadline
(`tests/e2e/restore_wait_test.go`): any change in the restore machine's
observable state — cluster phase, `status.restore` sub-phase and message,
StatefulSet replicas, restore Job and Job-pod state, `restoreApplied` — resets
the clock; 5 min with nothing changing fails, 15 min while a restore Job pod is
*Running* (slapadd is silent, so that step is opaque) fails, and a 30 min
ceiling is the loud backstop. Terminal negative evidence (a Job at
`BackoffLimitExceeded`, `status.restore.phase=Failed`) fails immediately instead
of waiting out any budget. Pure policy in `restoreBudget.verdict`, unit-tested
red-first off the measured incident trace.

Same signal as this entry wants, opposite failure mode: this entry is about a
stall that currently passes green, that one about a slow-but-advancing machine
that failed red (a `E2E_SCALE=1 E2E_BACKUP=1` run, 2026-09-15: the in-place
spec's bootstrapFrom wait timed out at 480 s on a restore that completed
afterwards). Whoever picks up the convergence half should reuse the shape —
sample a fingerprint, treat change as liveness, keep the trail for the failure
message — rather than invent a second mechanism.

Numbers worth keeping, because they say where restore time actually goes:
of the failing 480 s, ~347 s was spent before the first restore Job existed, in
coarse operator ticks (107 s CR → pod, 60 s → Ready, 60 s → preflight, 120 s in
preflight). The same specs against an idle single-site operator: 20-25 s
end-to-end. And `slapadd -q` — the term the artifact size actually drives — is
~19 µs/entry (1202 entries 25 ms → 250 002 entries 4.8 s, measured in the
slapd-init image), i.e. sub-second for the 1200-entry E2E_SCALE fixture. So an
inflated fixture lengthens restores through the *operator's* per-tick workload,
not through the bulk load, and a per-entry timeout coefficient would have been
fitted to the wrong variable.
