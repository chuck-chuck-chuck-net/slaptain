# ADR-060: Service accounts are SlapdUser resources, converged at every site from one contract

**Status:** Accepted (2026-12-17; built, e2e green on a single site, with ppolicy, and on a three-site mesh)
**Date:** 2026-12-16
**Supersedes:** ADR-009

## Decision as it stands (2026-12-17)

ADR-009 keeps the history; this record is the decision.

- **One `SlapdUser` per service account**, in the namespace of the
  `SlapdDatabase` it names (`databaseRef`), with a free `dn` under that
  database's suffix. Not end users, not groups, not ACLs.
- **The spec owns what it lists, per attribute.** Listed attributes are
  converged to the listed values; listed object classes are added if missing,
  never removed; attributes the spec does not list are never touched. No
  marker, no `adoptExisting`: an existing entry at the DN is adopted.
- **`ensure: present` (default) or `absent`.** `absent` deletes the entry.
  Deleting the resource leaves the entry and stops management; there is no
  finalizer.
- **The password comes from one Secret** (`secretRef`: `name`, `key`), with an
  optional `previousKey`, a second key of the same Secret: while it holds a
  value, both passwords bind. Secret keys are always named, never defaulted. The
  operator writes salted `{SSHA}` hashes itself, never through the Password
  Modify operation. No generated passwords.
- **Overlap where slapd allows it.** With the ppolicy overlay on the database,
  `userPassword` is single-valued: `previousKey` is refused with a condition,
  and nothing is written until it is removed. An entry whose effective policy
  has `pwdMustChange: TRUE` is refused outright.
- **Every site converges on its own; there is no writing site.** The contract:
  the same `SlapdUser` and the same Secret at every site, as for `SlapdMesh`.
  Within a site the operator writes to one pod. A site leaves a mismatching
  value alone while another site wrote it less than an hour ago, and reports
  it; older foreign writes, and its own, it converges.
- **Races are accepted**: under the contract every possible winner is correct,
  and syncrepl keeps the newer one. A creation race costs one delta-syncrepl
  fallback to refresh on the losing site.
- **Duplicates are refused symmetrically**: two `SlapdUser` naming the same
  normalised DN both get `DuplicateDN`, and neither is written.
- **ACLs stay on `SlapdDatabase.spec.acls`**; an account's DN is a string there.
- **Rejected:** ADR-009's marker and first-come ownership; a list inline in
  `SlapdDatabase`; DNs derived from the resource name; one writing site;
  creation staggered by site index; generated passwords; ACLs per account.
- **Evidence:** single site and ppolicy by e2e, each spec shown red by a
  product mutation; a three-site mesh: concurrent rotation, Secrets differing
  between sites, and a provoked creation race, which converged to one entry
  with one `entryUUID` on every pod.
- **Open:** whether the fallback to refresh is visible to monitoring; the
  cost of that refresh at size.
- **Related:** ADR-001, ADR-004, ADR-008, ADR-009, ADR-024, ADR-025, ADR-026,
  ADR-027, ADR-028, ADR-033, ADR-052, ADR-055.

## Context

Applications bind with service accounts. Today an account is directory content
like any other: seeded, or added by hand with `slctl ldapadd`, and its password
is changed by hand. Neither is declarative. `spec.seed` runs once per cluster
lifetime and then latches `SeedApplied`, so an account added to it later never
appears; an `ldapadd` in a Job is imperative and does nothing on day two.

What is wanted is what ADR-027 made of the replication identity: the password is
a projection of a Secret, a rotation is a Secret change, and the rotation
revokes the old password.

ADR-009 designed a `SlapdUser` for this and stayed Proposed. Three of its
answers do not survive a mesh and a migration:

1. **Ownership by a `description` marker** turns every account that arrives in
   a migrated dump into a `Conflict` until someone sets `adoptExisting`, and it
   writes a marker into entries the deployer considers theirs.
2. **One write target, the lowest-ordinal Ready pod**, is per site. The mesh
   question, which site writes, is not asked.
3. **Generated passwords** are per site. Two sites generating independently
   is two Secrets for one account.

The service account and the replication identity differ in one way that
decides the rest: `cn=repl-<db>` lives in a node-local database with exactly
one writer, and a service account lives in the replicated data tree, which
every pod of every site can write.

### What slapd allows

Read from the OpenLDAP 2.7.1 source; the default image is 2.7.2.

- **`userPassword` is multi-valued, and a bind accepts any matching value**
  (`servers/slapd/passwd.c`, `slap_passwd_check` loops over the values). So
  `{hash(new), hash(old)}` binds with either password.
- **The ppolicy overlay enforces one value.** `slapo-ppolicy(5)`: "This
  implementation enforces a single value for the userPassword attribute,
  despite its specification." `ppolicy_add` and `ppolicy_modify` refuse a
  second value with `CONSTRAINT_VIOLATION`, for every entry, whatever its
  policy (`cn=nopolicy` or 2.7's `no_policy` rule included) and whoever binds.
  The only setting that lifts it, `olcPPolicyDisableWrite`, does so on modify
  only, and disables quality, history and lockout bookkeeping for the whole
  database with it. The limit is the
  draft's model: one password per entry, so age, expiry and history have one
  meaning.
- **An administrator's write under `pwdMustChange: TRUE` sets `pwdReset`**
  (`ppolicy.c`, ITS#7084): the account may then bind only to change its own
  password. Quality, minimum age and history checks are skipped for an
  administrator.
- **`olcPPolicyHashCleartext` leaves a pre-hashed value alone**, so the
  operator's `{SSHA}` is stored as written even where `olcPasswordHash` names
  another scheme.
- **Revocation is of binds, not of sessions.** slapd does not re-check the
  credentials of a bound connection. A removed password stops new binds; an
  open connection lives until it closes or `olcIdleTimeout` closes it.

### What a race does

Read from `servers/slapd/syncrepl.c` (2.7.1), not measured.

- **Concurrent password writes** at two sites are two modifies of one
  attribute; delta-syncrepl in multi-provider mode resolves them by CSN, and
  the newer replace survives everywhere.
- **Concurrent creation** of one DN: the newer site receives the older add, its
  `entryCSN` is newer, and the add counts as success (`syncrepl_message_to_op`).
  The older site receives the newer add, gets `ALREADY_EXISTS`, and delta-sync
  "lost sync … switching to REFRESH". In refresh, `syncrepl_entry` finds the DN
  under another `entryUUID` ("allow for entries that were recreated with the
  same DN but a different entryUUID") and `dn_callback` replaces the older
  entry's content with the newer. Both sites end with the newer entry. Whether
  `entryUUID` itself ends equal on every pod is not settled by reading.
- **Concurrent deletion**: deleting an absent entry by replication counts as
  success.
- slaptain does not configure `strictrefresh`, so a fallback to refresh does
  not suspend listeners or drop client connections.

### Prior art

Every database operator of note manages users; the shape differs.

- **Separate resources:** mariadb-operator (`User`, `Grant`, password from
  `passwordSecretKeyRef`), Strimzi (`KafkaUser`, its ACLs in the same
  resource), CloudNativePG's `DatabaseRole`. CloudNativePG's inline
  `spec.managed.roles` (with `ensure: present|absent` and `passwordSecret`) is
  not deprecated, but the project documents it as no longer where the feature
  grows.
- **Inline:** cass-operator's `spec.users` (`secretName`, `superuser`).
- **Grants:** none of these manages object grants with the user, except
  Strimzi, whose ACLs are an unordered set.
- **Multi-cluster:** k8ssandra-operator copies Secrets to every data-plane
  cluster from a control plane (`ReplicatedSecret`), so every datacenter writes
  the same credentials. slaptain has no control plane (ADR-028); the same
  outcome is a contract on the user.

References: [mariadb-operator SQL resources](https://github.com/mariadb-operator/mariadb-operator/blob/main/docs/sql_resources.md),
[CloudNativePG declarative role management](https://github.com/cloudnative-pg/cloudnative-pg/blob/main/docs/src/declarative_role_management.md),
[Strimzi `KafkaUser`](https://strimzi.io/docs/operators/latest/configuring.html#type-KafkaUser-reference),
[cass-operator CRDs](https://docs.k8ssandra.io/reference/crd/cass-operator-crds-latest/),
[k8ssandra-operator architecture](https://docs.k8ssandra.io/components/k8ssandra-operator/architecture/).

## Options considered

### Where an account is declared

- **A. Inline list in `SlapdDatabase`** (`spec.serviceAccounts[]`). Fewest
  lines, no cross-resource reference, fits ADR-004. Rejected: an account cannot
  be owned apart from the database, and the precedent it rested on,
  CloudNativePG, has moved to a separate resource.
- **B. A separate `SlapdUser`** (chosen). Each account has its own object,
  status and history in Git; ownership can follow namespaces. The database must
  share the namespace, so a resource elsewhere cannot write into a directory it
  does not belong to.

The name stays `SlapdUser`, not `SlapdServiceAccount`: a Kubernetes
`ServiceAccount` is a different thing in the same `kubectl` session.

### How an account is owned

- **ADR-009's marker in `description`**, with `adoptExisting` and a `Conflict`
  phase. Rejected: migrated entries all start as conflicts, and the marker
  writes into content the deployer owns.
- **The spec, attribute by attribute** (chosen). Listing a DN claims it;
  listing an attribute claims that attribute. Adoption is the default because
  the common path is an entry that already exists.

### Two resources, one DN

- **Derive the DN from the resource name** (`cn=<metadata.name>,<parentDN>`),
  so Kubernetes' name uniqueness makes a duplicate impossible. Rejected: it
  makes the RDN value unique per namespace, which LDAP does not require
  (`cn=reader,ou=a` and `cn=reader,ou=b`), and it cannot express `_` or most
  `uid=` RDNs. Nor does a unique key in a list help: `cn=Dovecot, ou=config`
  and `cn=dovecot,ou=config` are one entry, so normalised comparison is needed
  in every design.
- **First come, first served**, by creation time or a latch in status, or a
  validating webhook. Rejected: ownership would depend on history, and a
  webhook only works where it is installed.
- **Symmetric refusal** (chosen). Computed from the current set at every
  reconcile; nothing is remembered.

### Who writes in a mesh

- **One designated site** (the database's `spec.seed.site`). Rejected: it is a
  global single writer with a manual failover, a consensus by configuration.
  The site that founded a mesh years ago may be gone, and with it every
  rotation, including the revocation of a leaked password.
- **Every site, staggered by mesh index** before creating. Rejected: it
  removes the race only when every site applies at the same moment. Under the
  skew GitOps actually has, a stagger either matches the skew and collides, or
  exceeds it and only slows creation down.
- **Every site, at once, under a contract** (chosen). No election, no ordering,
  nothing depends on one site.

### Overlapping rotation

- **Hard cut-over only**, the common denominator. Rejected: every rotation is
  then an outage for clients that hold the old password, and for clients
  outside the cluster, whose configuration changes by a separate rollout, that
  window has no bound.
- **Two accounts, alternating** (`-a` / `-b`), which works under ppolicy.
  Deferred: the client changes its bind DN as well as its password, and the
  operator would manage a pair. Added if a deployment needs overlap under
  ppolicy.
- **`previousKey`, where slapd allows several values** (chosen).

### ACLs

- **ACLs with the account, or as their own resources**, as Strimzi and
  mariadb-operator do with grants. Rejected: Kafka ACLs and SQL grants are
  sets; `olcAccess` is an ordered list where the first match wins and a `by`
  clause names groups and patterns, not one account. Split across resources,
  it needs priorities and an order no single object shows.
- **Unchanged on `SlapdDatabase.spec.acls`** (chosen). ADR-009 already noted
  that an ACL needs the account's DN only as a string, so there is no ordering
  between the two.

## Decision

### The resource

```yaml
apiVersion: ldap.chuck-chuck-chuck.net/v1alpha1
kind: SlapdUser
metadata:
  name: dovecot
  namespace: ldap
spec:
  databaseRef: example                  # same namespace; immutable
  dn: cn=dovecot,ou=config,o=example    # under the database suffix; immutable
  ensure: present                       # present (default) | absent
  objectClasses: [organizationalRole, simpleSecurityObject]
  attributes:
    description: ["Dovecot bind account"]
  password:                             # optional: absent leaves userPassword alone
    secretRef:
      name: dovecot-ldap
      key: password                     # required: the current password
      previousKey: previous             # optional: the old password, same Secret
status:
  observedGeneration: 3
  conditions:
    - type: Ready
    - type: PasswordInSync
    - type: DuplicateDN
```

- `dn` is parsed and must lie strictly under the database suffix; the suffix
  and the database's rootDN are refused.
- `attributes` may not name `objectClass` or `userPassword`, in any spelling
  the server accepts (case, options, OID); those have their own fields. It may
  name `pwdPolicySubentry`. A listed attribute with no values means absent.
  At most 64 attributes.
- The Secret's `key` must hold a non-empty value; an empty one is a condition,
  never a write that removes the password.
- **`key` is required and `previousKey` has no default.** The old password
  sits in the same Secret as the new one, so a rotation's two steps are each
  one apply of one object, and no sync can land the new password before the old
  one has moved. Without `previousKey` there is no overlap, whatever the Secret
  holds; with it, an empty or missing value is no overlap. Both are named
  because a credential read from a key nobody wrote down is a bad surprise.
- The parent entry must exist. The operator never creates it: a parent created
  at two sites is ADR-025's glue race. A missing parent is a condition and a
  requeue.

### Convergence at one site

The `SlapdUser` controller reconciles once the referenced `SlapdDatabase` is
`Running`, and writes to one pod: `<name>-write`'s pod when ADR-055's single
writer is on, otherwise the lowest-ordinal Ready read-write pod. It reads from
the pod it writes to, and on an error retries that pod rather than moving on
within a pass. It binds as the data rootDN.

1. **Duplicates.** List the namespace's `SlapdUser`s, keep those referencing
   the database, and normalise every `dn`. A DN claimed more
   than once: `DuplicateDN=True` on each claimant, naming the others; stop.
2. **Absent entry, `ensure: present`.** Add it with the listed object classes,
   attributes and password hashes. `ALREADY_EXISTS` is success; re-read.
3. **Present entry, `ensure: present`.** Compute the owned attributes'
   difference, and the password decision below; one modify carries all of it.
4. **`ensure: absent`.** Delete; `NO_SUCH_OBJECT` is success.

Every step reads before it writes (ADR-001); a double reconcile writes nothing.

### The password decision

A pure function of the stored values, the stored `entryCSN`, the time, the
site's own serverID range and the Secret's passwords:

- **In sync** when every stored value verifies against one of the Secret's
  passwords and every Secret password verifies against a stored value.
  Verification recomputes the salted hash; hashes are never compared as
  strings. In sync: no write.
- **Not in sync**, and the `entryCSN`'s serverID is outside this site's block
  and its timestamp less than **one hour** old: **defer**. The block is
  `serverIDBase+1 … serverIDBase+16`, ADR-028's stride (or `+replicas` when
  larger), not the pods that exist now: a pod removed by a scale-down still
  counts as this site's.
  `PasswordInSync=False`, reason `ForeignWriteRecent`, naming the serverID.
- **Not in sync otherwise**: replace `userPassword` with fresh `{SSHA}` hashes
  of the Secret's passwords. When the replaced value was a foreign write, the
  reason is `OverwroteForeignWrite`.
- `entryCSN` dates the last change of any attribute, so a foreign write of
  another attribute defers a rotation too. The cost is a delay, bounded by the
  hour or by the other site converging its own Secret.
- **An unparseable `entryCSN`** is not evidence of a local write: defer, as in
  ADR-008, reason `EntryCSNUnreadable`. An entry already in sync needs no
  verdict on its CSN.
- **The hour is exclusive**: a foreign write exactly one hour old is no longer
  recent. A CSN dated in the future, another site's clock ahead of ours, counts
  as recent; clocks that far apart break syncrepl's CSN order first.
- A stored value in another scheme (`{CRYPT}`, `{ARGON2}`) does not verify and
  is rewritten as `{SSHA}` once.

The hour is a constant, not a field. It is long against GitOps propagation and
short against "the site is gone".

### The contract with the user

> The same `SlapdUser` and the same Secret are applied at every site. Every
> site's operator converges on its own; a change costs at most one write per
> site and then settles. A site does not overwrite another site's recent
> write; it reports the disagreement. Races resolve as last writer wins, and
> under the contract every possible winner is correct.

What each case does:

| Case | Outcome |
|---|---|
| Sites apply a rotation within the replication lag | Each writes once; the newer hash survives and verifies everywhere; no further writes |
| One site applies a rotation first | It writes; the lagging site sees a recent foreign write and defers until its own Secret changes, then is in sync |
| A person edits the password through one site's pod | That site sees its own serverID and repairs it; other sites defer |
| A site is gone for good and wrote last | After an hour its write is no longer recent; the others converge |
| A rotation reaches one site's Secret but not another's within the hour | After the hour the lagging site writes its old password back; the rotation, including the revocation of a leaked password, holds only once every site has the new Secret. Deliver it everywhere within the hour |
| The Secret differs between sites, permanently | The sites alternate, one write per site per hour at most, and report `ForeignWriteRecent` / `OverwroteForeignWrite`; churn is bounded and visible |
| Sites create the entry within the replication lag | The older site falls back to refresh once and takes the newer entry |
| A writer outside the mesh (a hot-migration source, ADR-011) changes the password | Every site defers for an hour, then converges to its Secret |

### ppolicy

The operator reads the database's `cn=config` on the write pod:

- **Overlay present and `previousKey` holds a value:** `PasswordInSync=False`,
  reason `OverlapUnavailable`; no password write until `previousKey` is
  removed. Writing only the new password would revoke the old one at once,
  the outage `previousKey` asks to avoid (ADR-024: never half-honour a field).
- **Effective policy has `pwdMustChange: TRUE`:** reason `MustChangePolicy`;
  no password write. The effective policy is the entry's `pwdPolicySubentry`,
  else `olcPPolicyDefault` when the overlay has no rules (child entries of
  class `olcPPolicyScopedRule` or `olcPPolicyRegexRule`). With rules
  and no explicit subentry, the operator cannot tell which policy applies:
  reason `PolicyUndetermined`, resolved by listing `pwdPolicySubentry` in
  `attributes`.

This is ADR-052 applied: slaptain does what unmodified slapd allows and reports
the rest.

## Consequences

- **GitOps day two works**: an account is added, changed, rotated or removed by
  a commit. Accounts in a migrated dump are taken over by declaring them.
- **No finalizer, no generated Secret, no marker.** Deleting a resource cannot
  block, and nothing slaptain writes into the entry marks it as slaptain's.
- **Rotation without an outage** where ppolicy is absent: put the new password
  in `password`, the old in `previous`; roll the clients; empty `previous`.
- **Revocation is not disconnection.** A leaked password stops binding once its
  removal replicates; connections already bound survive until they close.
  Containment of a leak needs `olcIdleTimeout` or a restart as well.
- **A duplicate refuses from the moment both resources exist.** If the
  first claimant was written before the second appeared, that write stays;
  from then on neither is written until one is deleted.
- **A Secret that differs between sites is visible, not fatal**: bounded
  alternation and two conditions, never a write loop.
- **The deployer distributes Secrets.** slaptain does not; External Secrets or
  any equivalent does, as for every other Secret a mesh needs.
- **A rotation is picked up within the resync floor** (five minutes), or at
  once by any change to the `SlapdUser`. There is no Secret watch: ADR-044
  caches only Secrets the operator labels, and it never labels a user's. ADR-027
  accepted the same floor for the replication identity.
- **Cost**: a CRD, a controller, and the pure functions for duplicates,
  attribute difference and the password decision. The connection,
  the credentials and the `{SSHA}` code exist (ADR-027).

### Observed on a mesh

A creation race provoked on three sites (three adds within about 8 ms, one
from each site) ended with one entry on all twelve pods: the same content,
the same `entryCSN`, and one `entryUUID`. Four pods logged the delta-sync
fallback ("lost sync", "switching to REFRESH") once or twice; every site
reported `Converged` and `InSync`. One race is an observation, not a bound:
the outcome rests on syncrepl's newer-CSN-wins, which the source shows and
this run did not contradict.

### Evidence required before Accepted (met 2026-12-17)

Red first, per the test discipline; the mesh cases need a mesh before merge.

- Single site: create, adopt, change an attribute, rotate with and without
  `previousKey`, `ensure: absent`; the old password refused after rotation.
- ppolicy fixture: hard cut-over works; `previousKey` gives
  `OverlapUnavailable`; a `pwdMustChange` policy gives `MustChangePolicy`.
- Two `SlapdUser`s, one DN in two spellings: both `DuplicateDN`, no write.
- Mesh: rotation applied at both sites at once settles with at most one write
  per site; a Secret differing between sites alternates no faster than the
  deferral window; a creation race, provoked, leaves one entry with the same
  content on every pod, and its `entryUUID` on every pod recorded.

## Open

- **Seeing the fallback.** slapd logs "delta-sync lost sync on (<dn>),
  switching to REFRESH". Whether the exporter (ADR-033) can count it decides
  whether a creation race is alerted or only logged.
- **Refresh cost at size.** ADR-056 gives every delta-syncrepl database a
  session log; whether the fallback refresh is served from it or by a full
  present phase is to be measured.
- **Two accounts, alternating**, for overlap under ppolicy, if a deployment
  asks.

## Related

- ADR-001: double reconciles; every step reads before it writes.
- ADR-004: the CRD family `SlapdUser` joins.
- ADR-008: unreadable evidence is never a good verdict.
- ADR-009: superseded; its scope and its ACL decoupling carry over.
- ADR-024: a field that cannot be honoured is reported, not ignored.
- ADR-025: parents are never created; the seed race this avoids.
- ADR-026: the operator acts only on state it owns; here, what the spec lists.
- ADR-027: the Secret-to-`userPassword` projection this generalises.
- ADR-028: serverID ranges per site; a mesh applied identically at every site.
- ADR-033: where a race signal would be exported.
- ADR-052: what unmodified slapd allows, and no more.
- ADR-055: the single-writer pod as the write target.
