# ADR-020: An accesslog database is at least as restrictive as the database it journals

**Status:** Accepted
**Date:** 2026-08-25

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **The journal grants read to one identity and nothing to anyone else.** Every accesslog
  database carries exactly
  `to * by dn.exact="cn=repl-<db>,cn=slaptain-auth" read by * none` — the node-local
  replication identity of the database it journals (ADR-027). Without it the log inherits the
  frontend default of read, and every data-database ACL is bypassable through `reqMod`.
- **The same identity gets unlimited `olcLimits`** (time and size, soft and hard) on both the
  data database and its journal; a granted DN without the exemption caps at slapd's 500 entries.
  ACL and limits derive from one place, `internal/controller/replidentity.go`.
- **Fixed and derived, not user-supplied**, written in `ensureAccesslogDB` with the log and
  converged on every reconcile. No CRD field (ADR-024 R7).
- **rootDN bypass stays implicit:** the log's `olcRootDN` is `cn=admin,cn=config`, so
  `slctl --as config` reads it and the data rootDN (`--as admin`) is denied.
- **Offline `slapcat`/`slapadd` (ADR-014) never depend on a bind identity.**
- **The legacy `cn=replication,<suffix>` clause and limits value are gone** (ADR-027 step 4,
  2026-12-01); external consumers must present the node-local identity.
- **Rejected:** documenting the journal as sensitive; mirroring `spec.acls` onto the log (no
  correct translation); a `spec.replication.accesslogACLs` passthrough (no demonstrated need).
- **Status:** implemented; the 500-entry cap was caught red by this ADR's e2e spec on a
  three-site mesh. e2e `tests/e2e/authidentity_test.go` asserts the legacy DN's absence,
  `tests/e2e/scale_test.go` (gated `E2E_SCALE=1`) reads past the cap.
- **Open:** an accesslog ACL passthrough, if a concrete case appears.
- **Related:** ADR-004, ADR-008, ADR-014, ADR-019, ADR-024, ADR-027.

## Context

The operator creates the accesslog database with no `olcAccess` at all
(`ensureAccesslogDB`, `slapddatabase_controller.go:1099`). Neither the init
container nor any chart sets a frontend or global ACL. A slapd database with no
`olcAccess` inherits the frontend's default access, and that default is **read**:

```c
	/* servers/slapd/frontend.c */
	frontendDB->be_dfltaccess = ACL_READ;
```

```c
	/* servers/slapd/backend.c */
	be->be_dfltaccess = frontendDB->be_dfltaccess;
```

So the change journal is readable by anyone who can reach the port, including
anonymously.

That would be unremarkable if the data tree were equally open — and on a
`SlapdDatabase` with no `acls:` it is, since the same default applies. The gap is
the configured case, which is the normal one. Our own example fixture
(`tests/resources/example/database.yaml`) declares:

```yaml
    # userPassword hidden everywhere else (self-write + anon-auth only).
    - >-
      to attrs=userPassword
      by self write
      by anonymous auth
      by * none
```

Meanwhile the accesslog overlay logs every write, and a password change is a
write: the resulting `auditWriteObject` entry carries the new value in `reqMod`.
The journal therefore hands out, to anonymous readers, precisely the attribute
the database is configured to deny them. Every ACL a user writes on a data DB is
bypassable through that database's log, for any value that has been written since
the last purge.

This is not specific to `userPassword` — it applies to any attribute an ACL
restricts. `userPassword` is simply the case where the fixture makes the intent
unambiguous.

The gap was surfaced while working through ADR-019 and is independent of it:
a shared log has it, per-database logs have it. ADR-019 is nonetheless the right
moment to close it, because it rewrites `ensureAccesslogDB` anyway and gives each
log exactly one database whose ACL intent it must respect — which is what makes
the rule below expressible at all.

## Options considered

**Leave it; document that the accesslog is sensitive.** Rejected. The whole
point of `SlapdDatabase.spec.acls` is that the user states an access policy and
the operator enforces it. Enforcing it on one of two doors is not enforcement,
and the open door is the one nobody thinks to look at.

**Mirror the data DB's `spec.acls` onto the log.** Rejected. The rules are
written against the data DIT — they name `dn.subtree="ou=Mail,dc=example,dc=org"`,
`attrs=userPassword`, `by self` — and none of that has any meaning against
`auditWriteObject` entries under `cn=accesslog-*`. `by self` in particular would
silently match nothing. Translating data-tree ACLs into journal ACLs is a
transformation with no correct definition.

**Expose a `spec.replication.accesslogACLs` passthrough.** Rejected for now.
It is a real escape hatch, but there is no demonstrated need: exactly one
identity has a legitimate reason to read the journal, and the operator already
knows which. Adding user-facing ACL surface for a database the user never
declared is API weight ahead of demand. Revisit if a concrete case appears.

**Grant the replication identity, deny everyone else.** Chosen.

## Decision

**Each accesslog database carries an explicit `olcAccess` granting read to the
replication bind DN of the database it journals, and nothing to anyone else.**

- **R1 — The rule is fixed and derived, not user-supplied.** The operator writes
  exactly:

  ```
  to * by dn.exact="cn=replication,<suffix>" read by * none
  ```

  where `<suffix>` is the journalled database's suffix. It is the same identity
  and the same `dn.exact` form the data DB's own replication grant already uses
  (`applyACLs`, `slapddatabase_controller.go:676-682`), so the two stay in step by
  construction.

- **R2 — This adds no constraint that `applyACLs` does not already impose.**
  Delta-syncrepl consumers must read *both* the data DB and its log. On any
  database with `acls:` configured, a consumer that does not bind as
  `cn=replication,<suffix>` already fails against the data DB. Restricting the
  log to the same DN therefore changes nothing for a working topology and closes
  the bypass for everything else. This is the property that makes the change
  safe to fold into ADR-019 rather than stage separately.

- **R3 — rootDN bypass is the operator's access path, and stays implicit.** The
  log's `olcRootDN` is `cn=admin,cn=config`, and a rootDN bypasses ACLs, so the
  operator's own cn=config work is unaffected. Do not add an explicit grant for
  it; an ACL line that restates a bypass is noise that later readers will mistake
  for a requirement.

- **R4 — Offline paths are unaffected and must stay that way.** `slapcat` and
  `slapadd` in backup and restore Jobs (ADR-014) read the LMDB files directly and
  never evaluate ACLs. Nothing in this ADR may be implemented in a way that makes
  a Job depend on a bind identity.

- **R5 — The ACL is part of creating the log, not a separate reconcile step.**
  It is written in `ensureAccesslogDB` alongside the DB entry and its syncprov
  overlay, and converged on every reconcile like the data DB's ACLs are. A log
  that exists without its ACL is the exact state this ADR exists to prevent, so
  the window in which one exists must be as close to zero as the other two
  attributes' is.

## Consequences

- Anonymous and ordinary authenticated clients can no longer read any accesslog.
  For a cluster whose data DB has no `acls:` this is a tightening relative to
  today, deliberately: the journal is operator-managed infrastructure, not part
  of the user's data surface, and there is no reading of "the user did not
  configure ACLs" that implies "the change journal should be public".
- Diagnostics that need journal contents must bind as the config rootDN or as
  the replication identity. `slctl ldapsearch --as config` works because that DN
  is the log's own `olcRootDN`, so it is a rootDN bypass (R3); `--as replication`
  works because it is the grantee. `--as admin` — the *data* rootDN, and slctl's
  default — is denied on a log, which is correct: it is a different database with
  a different rootDN. Documented in the `slctl` table and `docs/slctl.md`, since
  the denial would otherwise read as a bug.
- `slctl inspect`'s naming-context checks read `namingContexts` from the rootDSE,
  which is frontend-governed and unaffected by per-database ACLs. The e2e should
  assert that explicitly rather than assume it, since the check is load-bearing
  for ADR-019's per-database log assertions.
- External peers must bind as `cn=replication,<suffix>` to consume delta from
  us. Per R2 this is already true wherever `acls:` is set; on an ACL-less
  database it becomes newly true. Called out here because `ExternalPeer.bindDN`
  is user-supplied and a mesh that relied on the permissive default would break
  — loudly, at the consumer, which is the right place.
- No CRD change, no RBAC change, no new Secret. The rule is derived from the
  suffix the operator already has in hand.

## Amendment (2026-09-12): the limits are part of the same contract

**What the original decision missed.** R1 answers *who* may read a database's
change journal. It does not answer *how much* they may read — and slapd answers
that separately, with `olcLimits`, whose default is 500 entries.

So the rule as shipped grants `cn=replication,<suffix>` read access to a journal
it can only read the first 500 records of. The same gap exists one database over:
the data DB's ACL grants the same identity read-all, and its searches cap at 500
too. A consumer's syncrepl search is an ordinary search: it is subject to the
provider's size limit like any other. The observable result is a directory that
stops replicating past its 500th entry, and a delta journal that stops being
usable past its 500th record, on a cluster reporting itself `Synced` — because
CSN comparison cannot see it either (ADR-008's own amendment).

This was captured live on a three-site mesh, where ADR-020's e2e spec — "the
replication identity can read its journal" — was **red**, not because the ACL
was wrong but because the journal had grown past 500 records.

**The addition.** The operator writes, on BOTH a data database and its accesslog
database, beside the ACL:

    olcLimits: dn.exact="cn=replication,<suffix>" time.soft=unlimited
               time.hard=unlimited size.soft=unlimited size.hard=unlimited

converged on every reconcile, per pod, in the same pass that converges the ACL.
Not a CRD field: the DN, its ACL and its limits are one contract the operator
owns end to end (ADR-024 R7 — a user who cannot change the DN has no business
capping its searches, and a value that caps it breaks replication silently).

**Why this is an amendment and not a new ADR.** The core principle is unchanged
and in fact strengthened: *an accesslog database is at least as restrictive as
the database it journals, and no more restrictive than the replication identity
needs.* ADR-020 wrote down the first half. This writes down the second, in the
only place slapd lets you say it.

**Verification.** Structurally invisible below 500 entries, which is why it
survived a green suite: `tests/e2e/scale_test.go` (gated `E2E_SCALE=1`) is the
many-entries vehicle — a generated seed of >1000 entries plus a journal-heavy
churn — and asserts both the convergence past the cap and the journal read past
it (ADR-024 Consequences).


## Related

- ADR-004 — ACLs are declared on `SlapdDatabase`; this keeps that declaration
  meaningful by closing the path around it.
- ADR-008 — replication credentials; `cn=replication,<suffix>` is the identity
  this ADR grants, and the uniform-password assumption is why one DN suffices.
- ADR-014 — backup and restore run offline `slapcat`/`slapadd` (R4).
- ADR-024 — where a tunable lives; R7 is why the limits above are operator-set
  rather than a CRD field.
- ADR-019 — one accesslog per data database. Independent of this gap, but the
  change that makes "the log of *this* database" a well-defined thing to write an
  ACL for, and the pass in which this is implemented.

## References

- `slapd.access(5)` — ACL syntax and evaluation order:
  <https://www.openldap.org/software/man.cgi?query=slapd.access>
- `slapo-accesslog(5)` — the audit schema; `reqMod` carries the modified values:
  <https://www.openldap.org/software/man.cgi?query=slapo-accesslog>
- OpenLDAP Administrator's Guide 2.6, *Access Control*:
  <https://www.openldap.org/doc/admin26/access-control.html>
- slapd sources, `git.openldap.org/openldap/openldap`:
  - `servers/slapd/frontend.c` — `frontendDB->be_dfltaccess = ACL_READ` (`:99`)
  - `servers/slapd/backend.c` — per-backend inheritance of the default (`:616`)
  - `servers/slapd/acl.c` — `be_dfltaccess` consulted when no ACL matches
    (`:206-211`)

---

## Amendment (2026-09-15): the granted identity is now two, additively

ADR-027 moves the replication bind identity to `cn=repl-<database>,cn=slaptain-auth`.
**The rule is unchanged; the DN it names is not** — and during the additive
migration window the rule names *both*:

```
to * by dn.exact="cn=repl-<database>,cn=slaptain-auth" read
     by dn.exact="cn=replication,<data suffix>" read
     by * none
```

Still exactly one `olcAccess` value, still ending `by * none` — only the `by`
clauses doubled. One rule with two clauses rather than two chained rules on
purpose: the clauses select disjoint DNs so their order is cosmetic, but keeping
them together means the trailing `by * none` (R1's whole point — a log with no
matching rule inherits the frontend default of *read*) has one spelling that can
go wrong instead of two.

The same doubling applies to the **`olcLimits` exemption** this ADR's 2026-09-12
amendment added, on the data database and on the journal. An `olcLimits` value
carries exactly one selector, so the exemption becomes a two-element list rather
than an edited string. This is not bookkeeping: an identity granted read without
a matching exemption caps at slapd's default `sizelimit` of 500, which is the
defect that amendment was written from and which no fixture-sized directory can
reveal. Granting a DN and exempting a DN are one action in two attributes; both
now derive from a single place in `internal/controller/replidentity.go`.

The legacy clause and the legacy limits value are kept **only** for the
migration window, so a provider that has cut over still accepts a consumer that
has not. Removing them is ADR-027 migration step 4, a separate release; the unit
tests and `tests/e2e/authidentity_test.go` assert their presence so an early
removal fails loudly rather than silently killing a not-yet-upgraded peer.

## Amendment (2026-12-01): one identity again

ADR-027 step 4 removed the legacy clause and the legacy `olcLimits` value. The
journal's single rule is `to * by dn.exact="cn=repl-<db>,cn=slaptain-auth" read
by * none` again, and the 2026-09-15 amendment's requirement holds in its
simplest form: one granted identity, one exemption, both derived in
`internal/controller/replidentity.go`. The unit tests and
`tests/e2e/authidentity_test.go` now assert the legacy DN's absence, and the e2e
binds as a planted legacy entry and requires the journal to read empty.

## Amendment 2026-12-13: corrections

- R1's rule, R2's "a consumer that does not bind as `cn=replication,<suffix>`",
  Consequences, "External peers must bind as `cn=replication,<suffix>`", the 2026-09-12
  amendment's `olcLimits: dn.exact="cn=replication,<suffix>" …`, and Related, "ADR-008 —
  `cn=replication,<suffix>` is the identity this ADR grants": all name the identity retired
  at ADR-027 step 4. Per the 2026-12-01 amendment the granted and exempted identity is
  `cn=repl-<db>,cn=slaptain-auth` (`operator/internal/controller/replidentity.go:60-90`),
  and a consumer from us must present it. The principle of R1 and R2 is unchanged.
