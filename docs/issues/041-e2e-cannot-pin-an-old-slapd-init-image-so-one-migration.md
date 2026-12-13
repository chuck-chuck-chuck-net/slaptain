---
id: 41
title: "e2e cannot pin an old `slapd-init` image, so one migration failure mode has no guard"
state: open
labels: []
created: 2026-08-25
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #41 e2e cannot pin an old `slapd-init` image, so one migration failure mode has no guard

The 2026-08-25 "syncrepl stanzas written to a pod whose accesslog DB does not
exist" fix is proven only by hand-run live scenarios. A permanent regression test
needs pods whose init container predates the per-database accesslog directory
creation, because the missing thing is a *directory on a PVC the operator cannot
touch* (ADR-018) — unlike a `cn=config` shape, which a spec can manufacture by
hand. (The gated ADR-019 R8 migration spec did exactly that trick; it was
removed with R8 on 2026-09-14, and manufacturing a `cn=config` pre-state against
a live operator is part of what went wrong there — see ADR-026 C1.)

What is missing is a fixture capability: deploying a cluster with `spec.images`
pinned to a chosen older init tag, then upgrading the operator underneath it.
That overlaps with "e2e framework: specs cannot provision their own topology"
above and should probably be solved with it rather than separately.

---
