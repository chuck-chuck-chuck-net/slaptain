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

ADR-060 (Proposed) supersedes ADR-009 and answers its open questions: the
account lives in the replicated tree; the spec owns what it lists, attribute by
attribute, and adopts an existing entry; deleting the resource leaves the entry,
`ensure: absent` deletes it; every site converges on its own under a contract of
identical resources and Secrets, with no writing site; overlapping rotation via
`previousKey` where slapd allows two values, a hard cut-over under ppolicy.

Done when: ADR-060's "Evidence required before Accepted" is met: a `SlapdUser`
creates, adopts, rotates (with and without overlap) and removes an account, e2e
shows the old password refused after a rotation, red first, and the mesh cases
have run on a mesh.
