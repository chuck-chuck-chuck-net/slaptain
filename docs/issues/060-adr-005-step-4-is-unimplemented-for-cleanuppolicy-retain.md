---
id: 60
title: "ADR-005 step 4 is unimplemented for `cleanupPolicy: Retain`"
state: open
labels: []
created: 2026-09-15
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #60 ADR-005 step 4 is unimplemented for `cleanupPolicy: Retain`

**What:** ADR-005's teardown sequence says the operator removes the database's
syncrepl stanzas **in both cases** — `Delete` and `Retain`. The `Delete` path
now does the right thing by construction: the stanzas are attributes of the data
DB entry and die with it (verified 2026-09-14 while fixing the non-leaf delete).
The `Retain` path does not. The CR is finalized, the operator stops managing the
database, and the stanzas it previously wrote stay on every pod.

**Why nothing dangles today:** the stanzas name *this* database, and under
`Retain` this database stays. The retained configuration is self-consistent and
slapd keeps replicating it — which is arguably what `Retain` should mean. The
gap is between the ADR's wording and the code, not (yet) between the code and a
broken cluster.

**Where it could bite:** a retained database is orphaned configuration — nothing
converges it any more. If the cluster's replica count later changes, those
stanzas still name the old peer set, because no controller owns them; the
database then replicates against a topology that no longer exists. Whether that
is "as intended" for a deliberately abandoned database or a leak is a decision
nobody has made. ADR-005's own text implies the latter.

**Decide first, then implement.** Does `Retain` mean *"stop managing, leave it
exactly as it is"* — then amend ADR-005 step 4 to say so and this closes as a
doc fix — or *"leave the data, unwire the replication"* — then implement stanza
removal for `Retain` and the ADR stands as written? The second is the larger
job and needs care: removing stanzas is a `cn=config` write against a database
the operator has just disowned, so ADR-026 R2 applies — it must be authorised by
the operator's own record of what it wrote, never by inspecting what happens to
be there at teardown time.

**Found:** 2026-09-14, while fixing `cleanupPolicy: Delete` on replicated
databases; deliberately not folded into that change.

---
