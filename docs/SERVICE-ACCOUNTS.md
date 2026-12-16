# Service Accounts

Applications bind to the directory with service accounts. A `SlapdUser`
declares one: an entry in a database's data tree whose object classes,
attributes and password the operator converges, and whose password is a
projection of a Secret. Adding, changing, rotating and removing an account is
then a change to two Kubernetes objects.

Design record: [ADR-060](adrs/adr-060-service-accounts-converged-at-every-site.md).

A `SlapdUser` is for bind identities. It does not manage end users, groups or
ACLs: access is granted on the `SlapdDatabase`, by DN.

## A first account

The Secret holds the password; its keys are always named in the `SlapdUser`,
never defaulted.

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: dovecot-ldap
  namespace: ldap
stringData:
  password: <the account's password>
---
apiVersion: ldap.chuck-chuck-chuck.net/v1alpha1
kind: SlapdUser
metadata:
  name: dovecot
  namespace: ldap
spec:
  databaseRef: example                  # a SlapdDatabase in this namespace; immutable
  dn: cn=dovecot,ou=config,o=example    # under the database's suffix; immutable
  objectClasses: [organizationalRole, simpleSecurityObject]
  attributes:
    description: ["Dovecot bind account"]
  password:
    secretRef:
      name: dovecot-ldap
      key: password
      previousKey: previous             # optional; see "Rotation"
```

The parent entry, here `ou=config,o=example`, must exist; seed it with the
database. The operator never creates a parent.

Give the account its access on the `SlapdDatabase`, by DN. Binding needs
`auth` on `userPassword`:

```yaml
spec:
  acls:
    - 'to attrs=userPassword by self write by anonymous auth by * none'
    - 'to dn.subtree="ou=people,o=example" by dn.exact="cn=dovecot,ou=config,o=example" read by * none'
    - 'to * by * read'
```

`kubectl get slapduser -n ldap` (short name `su`) shows `Ready`. To see why it
is not:

```bash
kubectl get su dovecot -n ldap -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
```

Bind as the account with `slctl`:

```bash
slctl ldapsearch -n ldap --as cn=dovecot,ou=config,o=example --password '<password>' \
  -b '' -s base namingContexts
```

A refused password answers `ldap_bind: Invalid credentials (49)`.

## What the spec owns

- **`dn` and `databaseRef`** are fixed at creation. `dn` must lie strictly
  under the database's suffix; the suffix itself and the database's rootDN are
  refused (`InvalidDN`).
- **`objectClasses`** are added if missing, never removed.
- **`attributes`** are converged to exactly the listed values, attribute by
  attribute. An attribute listed with `[]` is removed. Attributes the spec does
  not list are never touched. `objectClass` and `userPassword` are refused here
  in any spelling (case, options, OID): they have their own fields.
  `pwdPolicySubentry` is allowed. At most 64 attributes.
- **`password`** makes `userPassword` a projection of the Secret. Unset, the
  operator leaves `userPassword` alone.
- **`ensure`** is `present` (the default) or `absent`. `absent` deletes the
  entry.

Deleting the `SlapdUser` leaves the entry in the directory and stops managing
it. There is no finalizer. To remove an account, set `ensure: absent`, wait for
`Ready=True/Absent`, then delete the resource.

The operator writes `userPassword` as salted `{SSHA}` hashes and compares by
recomputing the hash, never as strings. It never generates a password.

Name attributes by their primary name and write values in the form slapd
stores them. An alias (`localityName` for `l`) or a DN value with
non-canonical spacing reads back differently from what was written, so every
pass would write again; the operator reports `AttributeUnstable` instead,
naming the attributes.

## Adopting existing accounts

An entry already at the DN is adopted: there is no marker and no opt-in. This
is the path for accounts that arrive with a migrated dump
([MIGRATION-PLAN.md](MIGRATION-PLAN.md)).

On adoption, the operator adds the listed object classes that are missing and
replaces the listed attributes that differ. With `password` set, it replaces
`userPassword` unless every stored value verifies against the Secret's
passwords. A stored value in another scheme (`{CRYPT}`, `{ARGON2}`, …) never
verifies, so it is rewritten as `{SSHA}` once.

To adopt an account without changing its password, put the password the
clients already use into the Secret. To adopt only its attributes, leave
`password` unset.

Apply the `SlapdUser` once the entry is in the directory. Applied earlier, it
creates the entry as soon as the parent exists.

An entry written by a server outside this site (another site, or a migration
source still replicating in) carries that server's ID in its `entryCSN`. If
that write is less than an hour old, the password waits for it to age
(`ForeignWriteRecent`; see [Multi-site](#multi-site)).

## Rotation

The operator does not watch Secrets ([ADR-044](adrs/adr-044-label-filtered-cache.md)).
A changed Secret is picked up at the next resync, within five minutes, or at
once by any change to the `SlapdUser`, an annotation included:

```bash
kubectl annotate su dovecot -n ldap example.com/rotated="$(date -u +%FT%TZ)" --overwrite
```

### Hard cut-over

1. Change the value under `key` in the Secret.
2. Once picked up, `userPassword` holds only the new password. The old one is
   refused as soon as the change has replicated; clients still holding it
   fail until they are updated.

### With overlap

`previousKey` names a second key of the same Secret. While it holds a
non-empty value, both passwords bind.

1. In **one** apply of the Secret: the new password under `key`, the old one
   under `previousKey`. Both bind.
2. Roll the clients to the new password.
3. Empty the value under `previousKey`, or remove the key. The old password is
   refused once the change has replicated.

Both passwords sit in one Secret so that each step is one apply: no sync can
land the new password before the old one has moved. `previousKey` may stay in
the spec permanently; a missing or empty value is no overlap.

### What a rotation revokes

Binds, not sessions. slapd does not re-check the credentials of a bound
connection: an old password stops new binds, and a connection already bound
with it lives until it closes or slapd's `olcIdleTimeout` closes it. Containing
a leaked password takes the rotation and the end of those connections.

## ppolicy

slaptain does not configure the ppolicy overlay. Where the data database
carries it, the operator reads its configuration on the pod it writes to:

- **The overlay enforces one `userPassword` value** (`slapo-ppolicy(5)`), so
  there is no overlap. While `previousKey` holds a value,
  `PasswordInSync=False/OverlapUnavailable` and no password is written; the
  rest of the entry is still converged. Writing the new password alone would
  revoke the old one at once, which is what `previousKey` asks to avoid. A
  hard cut-over works.
- **An effective policy with `pwdMustChange: TRUE`** would make the operator's
  write set `pwdReset`, after which the account may bind only to change its
  own password. The operator does not write: `MustChangePolicy`.
- **The effective policy** is the entry's `pwdPolicySubentry`, else the
  overlay's `olcPPolicyDefault`. When the overlay has rules (child entries of
  class `olcPPolicyScopedRule` or `olcPPolicyRegexRule`) and the entry names no
  `pwdPolicySubentry`, the operator cannot tell which policy applies:
  `PolicyUndetermined`. List `pwdPolicySubentry` in `attributes` to resolve it.

An administrator's write is exempt from quality, minimum-age and history
checks, and the overlay keeps a pre-hashed value as written. Measured on one
site with the overlay and no `pwdMustChange`: a hard cut-over left no
`pwdReset`, and the overlay set `pwdChangedTime`.

## Multi-site

The contract:

> The same `SlapdUser` and the same Secret are applied at every site. Every
> site's operator converges on its own; a change costs at most one write per
> site and then settles. A site does not overwrite another site's recent
> write; it reports the disagreement. Races resolve as last writer wins, and
> under the contract every possible winner is correct.

There is no writing site. `charts/slapd-mesh` renders the same `SlapdUser`
objects at every site from one values file; it creates no Secret. Deliver the
Secret to every site with your own tooling (External Secrets or an equivalent),
as for every other Secret a mesh needs.

What each site does when `userPassword` does not verify against its Secret:

- **The entry was last written by this site** (its `entryCSN` carries a
  serverID from this site's block, `serverIDBase+1` to `serverIDBase+16`, or
  `+replicas` when larger): it writes.
- **Another site wrote it less than an hour ago**: it defers.
  `PasswordInSync=False/ForeignWriteRecent`, naming the serverID. Any
  attribute's change dates the `entryCSN`, so a foreign write of another
  attribute defers a rotation too.
- **Another site wrote it an hour ago or more**: it writes.
  `PasswordInSync=True/OverwroteForeignWrite`, naming the serverID.

Consequences for a rotation:

- **Deliver the new Secret to every site within the hour.** A site that still
  holds the old Secret an hour after another site wrote the new password
  writes the old one back. This applies to revoking a leaked password above
  all: every site must have the new Secret.
- **A Secret that differs between sites permanently** makes the sites
  alternate, at most one write per site per hour, each reporting
  `ForeignWriteRecent` or `OverwroteForeignWrite`. The churn is bounded and
  visible, never a write loop.
- **A site that is gone for good** stops counting an hour after its last write.
- **Two sites creating the entry at once**: syncrepl keeps the newer entry; the
  older site falls back to a refresh once to take it.

This is what the operator implements from the design; it has not yet been
measured on a mesh.

## Where the operator writes

At each site, to one pod: the pod behind `<cluster>-write` when
`spec.singleWriter` is on ([WRITE-ENDPOINT.md](WRITE-ENDPOINT.md)), otherwise
the lowest-ordinal Ready read-write pod. It binds as the database's rootDN,
which ACLs do not restrict, and reads before it writes, so a pass with nothing
to change writes nothing. It waits for the `SlapdDatabase` to be `Running`.

## Conditions

`Ready`:

| Status / reason | Meaning |
|---|---|
| `True/Converged` | the entry matches the spec at this site |
| `True/Absent` | `ensure: absent` and the entry is gone |
| `False/DatabaseNotReady` | the `SlapdDatabase` is missing or not `Running` |
| `False/InvalidDN` | `dn` is not strictly under the suffix, or is the rootDN |
| `False/DuplicateDN` | see `DuplicateDN` |
| `False/NoWritePod` | no read-write pod is eligible for writes |
| `False/ParentMissing` | the parent entry does not exist |
| `False/PasswordNotInSync` | see `PasswordInSync` |
| `False/AttributeUnstable` | a listed attribute was written but reads back differently |
| `False/ReconcileError` | a read or write failed; the message has the error; retried |

`PasswordInSync`, present only when `password` is set:

| Status / reason | Meaning |
|---|---|
| `True/InSync` | `userPassword` verifies against the Secret |
| `True/Converged` | this site replaced `userPassword` |
| `True/OverwroteForeignWrite` | this site replaced a value another site wrote an hour ago or more |
| `False/ForeignWriteRecent` | another site wrote the entry less than an hour ago; this site defers |
| `False/EntryCSNUnreadable` | the `entryCSN` does not parse, so the writer is unknown; this site defers |
| `False/OverlapUnavailable` | ppolicy, and `previousKey` holds a value |
| `False/MustChangePolicy` | the effective policy has `pwdMustChange: TRUE` |
| `False/PolicyUndetermined` | ppolicy rules exist and the entry names no `pwdPolicySubentry`, or the named policy cannot be read |
| `False/SecretNotFound` | the Secret does not exist |
| `False/PasswordKeyEmpty` | the value under `key` is missing or empty |

`DuplicateDN`: `False/Unique`, or `True/DuplicateDN` naming the other
`SlapdUser`s.

## Troubleshooting

| Reason | What to do |
|---|---|
| `DatabaseNotReady` | Fix the `SlapdDatabase` first; the account follows. |
| `InvalidDN` | `dn` is immutable: create a `SlapdUser` with a valid DN and delete this one. |
| `DuplicateDN` | Two `SlapdUser`s of one database name the same entry, compared normalised (`cn=Dovecot, ou=config` and `cn=dovecot,ou=config` are one entry). Neither is written. Delete one. |
| `ParentMissing` | Create the parent entry (seed, or `slctl ldapadd`). Retried every 30 s. |
| `NoWritePod` | No read-write pod is Ready and free of an authorship hold; see the `SlapdCluster`. Retried every 30 s. |
| `AttributeUnstable` | Use the attribute's primary name and the value as slapd returns it (`slctl ldapsearch -b <dn> -s base <attr>`). |
| `SecretNotFound`, `PasswordKeyEmpty` | Create the Secret or fill the key. `userPassword` is left alone meanwhile, and an entry that does not exist yet is not created. |
| `ForeignWriteRecent` | Another site wrote within the hour. Expected during a rotation applied at different times; check that every site has the same Secret. Clears when the Secrets agree, or writes after the hour. |
| `OverwroteForeignWrite` | Once, after a site went away or a migration source wrote: expected. Repeatedly: the Secret differs between sites. |
| `EntryCSNUnreadable` | Read the entry's `entryCSN` with `slctl ldapsearch -b <dn> -s base entryCSN`. The password is not written until it parses or already matches. |
| `OverlapUnavailable` | Empty `previousKey`'s value and rotate by hard cut-over. |
| `MustChangePolicy` | Give the account a policy without `pwdMustChange` and name it in `attributes.pwdPolicySubentry`. |
| `PolicyUndetermined` | List `pwdPolicySubentry` in `attributes`, naming a policy entry that exists. |
| `ReconcileError` | Read the message; the operator log has the same error. |

## Limits

- One `SlapdUser` is one entry in one database of its own namespace.
- The operator never creates a parent entry, never generates a password, never
  distributes a Secret between sites.
- No overlap under ppolicy.
- A Secret change waits for the five-minute resync unless the `SlapdUser` is
  touched.
- A rotation revokes binds, not established connections.
- ACLs stay on `SlapdDatabase.spec.acls`.
