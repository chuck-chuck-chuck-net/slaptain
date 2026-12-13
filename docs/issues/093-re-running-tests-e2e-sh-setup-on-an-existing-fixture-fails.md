---
id: 93
title: "Re-running `tests/e2e.sh setup` on an existing fixture fails on a field conflict — to investigate"
state: open
labels: []
created: 2026-12-03
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #93 Re-running `tests/e2e.sh setup` on an existing fixture fails on a field conflict — to investigate

`teardown` → `setup` → `test` works. `setup` a second time over a fixture it
created fails at the mesh release:

```
conflict with "manager" using ldap.chuck-chuck-chuck.net/v1alpha1:
.spec.replication.accesslogPurge.retention
```

What the managed fields show (2026-12-03, on a fixture no spec had touched):
Helm applies `retention: "48h"`, the stored value is `"48h0m0s"`, and the
field — with `spec.credentials` — is owned by `manager`, the operator, via an
`Update`. The likeliest writer is the finalizer add in the SlapdDatabase
Reconcile (`r.Update(ctx, sd)` on the whole object), which re-serialises
`metav1.Duration` in its canonical form; the next Helm apply of `"48h"` then
changes a field another manager owns. Not confirmed: whether the Update is the
writer, and whether `spec.credentials` is a defaulted struct taken over the
same way.

If confirmed, the fix is a patch that touches only `metadata.finalizers`
(add and remove), which also stops the operator claiming user spec fields at
all — worth checking for the other CR kinds that add a finalizer the same way.
Not on any user path that is known to break: it bites whoever re-applies a
chart over a running cluster, which is also what a GitOps controller does.
