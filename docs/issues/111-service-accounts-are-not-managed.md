---
id: 111
title: "Service accounts are not managed: no SlapdUser, no rotation from a Secret"
state: open
labels: [kind::design, area::operator]
milestone: "after the first production deployment"
created: 2026-12-13
source: "an adoption review of v0.6.0"
---

# #111 Service accounts are not managed: no SlapdUser, no rotation from a Secret

ADR-009 designs a `SlapdUser` resource for service accounts (bind identities
for applications): declared, written to one read-write pod and replicated, owned
through a marker, retained by default. It is still Proposed and not built; there
is no `SlapdUser` kind. Today a service account is directory content like any
other: seeded, or added by hand (`slctl ldapadd`), and its password is changed by
hand. A hand-run OpenLDAP deployment does the same, so this is no regression,
which is why it is scheduled after the first production deployment.

Wanted: declarative service accounts whose password is converged from a Secret,
so a rotation is a Secret change (the way ADR-027 made the replication identity
rotatable) and revokes the old password.

Open in ADR-009 before building: whether an account lives in the replicated tree
(one writer, replicated, the ADR's design) or node-locally like ADR-027's
identity (no replication, every pod converged); how the operator recognises an
account it owns without touching ones it does not (ADR-026 R2); and what deleting
the resource does.

Done when: ADR-009 is accepted with those answers, a `SlapdUser` creates, rotates
and (per policy) removes an account, and e2e shows the old password refused after
a rotation, red first.
