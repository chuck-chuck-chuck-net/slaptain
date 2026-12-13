---
id: 52
title: "Rotating `replication-password` does not revoke the leaked credential"
state: closed
closed: 2026-12-01
resolution: "DONE (2026-12-01, ADR-027 step 4)"
labels: []
created: 2026-09-28
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #52 Rotating `replication-password` does not revoke the leaked credential

**Closed by step 4**, not by the interim runbook: the legacy identity is no
longer granted `olcAccess` or `olcLimits` on the data database or its journal,
so a stale `cn=replication,<suffix>` reads nothing from the journal and gets
nothing beyond what the user's own `spec.acls` give any authenticated identity.
A rotation of the Secret now revokes the only identity the operator grants.
Deleting the leftover entry is the optional manual step in `docs/UPGRADING.md`.
The original entry follows.

**What:** `ensureReplicationUser` is create-only — it searches for
`cn=replication,<suffix>`, finds it, and returns without comparing anything
(`slapddatabase_controller.go:2013`). ADR-027 made the *node-local* identity
converged, so a rotation of the Secret's `replication-password` does move
`cn=repl-<db>,cn=slaptain-auth` and every stanza's `credentials=` (measured 52 s
across four pods). The legacy entry is not touched: it keeps the **old**
password, and ADR-027 steps 2+3 deliberately keep its `olcAccess` read-all and
its `olcLimits` exemption on both the data DB and the journal.

**Consequence:** rotation today is hygiene, not containment. If the password
leaked, the leaked value still binds as `cn=replication,<suffix>` afterwards,
with read over the whole data tree *and* over the accesslog — which is the
ADR-020 bypass surface (an anonymous read of a shared journal once returned
`reqMod: userPassword:+ {SSHA}…` for a user the data DB denies; the legacy
identity is explicitly granted there). There is no revocation path that the
operator performs.

**Why it is not the DONE item above:** that entry closed the two-store
*drift* problem and records this window's caveats as an availability concern —
"rotating the Secret mid-window strands the create-only legacy entry", i.e. a
not-yet-upgraded peer locks out. The security reading is sharper and is written
down nowhere: the stale copy is not merely useless, it is a live credential the
rotation was supposed to kill.

**The real fix is already scheduled:** ADR-027 migration step 4 drops the legacy
grants, which makes the stale entry inert (deleting the entry itself stays a
manual cleanup — ADR-026 R2, it is replicated state the operator does not own).
Until that release lands, an incident cannot wait, so what is missing is the
interim answer.

**Options considered:**

1. **Converge the legacy entry too** — a small change to `ensureReplicationUser`,
   and rejected: it writes into the replicated customer tree on every pass,
   which is exactly the shared multi-writer state ADR-026 R2 forbids and half of
   why ADR-027 moved the identity out.
2. **Runbook** (preferred): rotate the Secret, then delete or repair
   `cn=replication,<suffix>` by hand, accepting that un-upgraded peers break
   until they upgrade. Matches the ADR-019 R8 precedent — a manual runbook in
   preference to an unsafe automated write.
3. **Make step 4 conditional** on observing that every peer is upgraded. The
   operator cannot see a remote site's auth database, so cross-site this
   collapses back into (2).

**Wanted:** an ADR-027 amendment stating the leaked-credential case explicitly
(rotation ≠ revocation while the legacy grants stand), plus the (2) runbook
written down where an operator under time pressure will find it. Step 4 then
closes it for good.

---
