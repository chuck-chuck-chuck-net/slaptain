# Upgrading slaptain

What an operator upgrade does to a **running** mesh, per release. Read the entry
for every version you cross, not only the one you land on. A fresh install never
needs this file.

For *what changed and why*, read `CHANGELOG.md` — it is the release note and
the place a change is argued. This file is the procedure: when each change
lands, what reports what while it does, and exactly what to set. Where the two
would say the same thing, it belongs here and `CHANGELOG.md` points at it.

---

## v0.8.0 — one rolling restart, the last one an operator upgrade forces

### Before you upgrade any site, in this order

1. **Apply the CRDs at every site** before upgrading the operator. The release
   adds the `SlapdUser` CRD, which `helm upgrade` does not install, and the
   `SlapdCluster` CRD gains `status.formedAt`:

   ```bash
   kubectl apply --server-side --force-conflicts -f \
     https://github.com/chuck-chuck-chuck-net/slaptain/releases/download/v0.8.0/slaptain-crds.yaml
   ```

2. **On every TLS cluster, find what binds as `cn=admin,cn=config` over
   `ldap://`**, and check that the cluster's certificate names
   `<name>.<ns>.svc.<domain>` (ADR-058, below).
3. **If anything besides slaptain reads the backup bucket**, prepare it for
   backup sets, and grant `s3:ListBucket` on the prefix (ADR-014, below).
4. **Upgrade the operator.** Each cluster without a `spec.images` tag rolls
   once, to this release's images and, with `spec.monitoring.enabled`, to the
   `slapd-exporter` 0.0.2 sidecar. Nothing else rolls a pod.

### Operator upgrades stop restarting slapd; this one restarts it once (ADR-059)

Until this release, every operator upgrade replaced every slapd pod of every
cluster without a `spec.images` tag, because the default images followed the
operator's tag. From this release on, the operator keeps the images a cluster's
StatefulSet already runs, for the read-write and read-only fleets and for the
mkdir, backup and restore Jobs. An operator upgrade restarts no pod, unless the
release raises the **data-plane epoch** and says so here.

**This release raises the epoch to 1**, because ADR-058's enforcement lives in
the `slapd-init` image. Each cluster without a `spec.images` tag is rolled once
to this release's images, as every upgrade did before. Each StatefulSet then
carries two annotations on the object (not on the pod template, so they roll
nothing): `ldap.chuck-chuck-chuck.net/data-plane-epoch: "1"` and
`ldap.chuck-chuck-chuck.net/images-input`, the `spec.images` input its images
were resolved from: `select=lmdb1.0/pure,slapd=,init=` when nothing is set, and
the `slapd` and `init` repositories as written when you set them.

What still changes the images:

- **Your edit of `spec.images`.** Changing `select` or a `repository`, or
  removing a pin, resolves the images again at the running operator's tag. A
  `repository` alone (a mirror registry) does not pin: the cluster keeps its
  images across operator upgrades like any other. A `tag` pins: it is used
  exactly as written and the epoch never overrides it; with a tag on only one
  of the two images, the other still follows the operator's tag, as before.
- **A release that raises the epoch.** It is the only way a release changes the
  pod template.

Rolling the operator back to a release with a lower epoch restarts nothing
either: a StatefulSet above the operator's epoch keeps its images.

To see what a cluster runs:
`kubectl get sts <name> -o jsonpath='{.metadata.annotations}{"\n"}{.spec.template.spec.containers[0].image}'`.

### On a TLS cluster, the `cn=config` admin binds over TLS only (ADR-058)

With `spec.ldap.tls.enabled`, slapd refuses a plaintext bind as
`cn=admin,cn=config` with `confidentialityRequired` (13). The init container
sets this at pod start, so it takes effect on each pod the first time it starts
with this release's `slapd-init` image (with the upgrade's roll, unless
`spec.images` pins the data-plane images). The operator already configures its pods over `ldaps` and is unaffected;
clusters with TLS off are unaffected.

**Before you upgrade, find what binds as the config admin over `ldap://`** —
your own scripts, runbooks and tools. After the upgrade they fail with error 13
on a TLS cluster, and slapd logs each attempt as
`RESULT tag=97 err=13 … text=confidentiality required`. Move them to
`ldaps://<host>:636` (the Service) or `:1025` (a pod), to StartTLS (`-ZZ`), or,
inside the pod, to `ldapi`. `slctl` does this by itself: `--as config` uses
`ldaps` on a TLS cluster, and `inspect` and `debug` negotiate TLS before their
`cn=config` reads; a `slctl` older than this release gets error 13 there.

**Check that each TLS cluster's certificate names that cluster.** The operator
verifies every pod against the cluster's client Service name
`<name>.<ns>.svc.<domain>` (it is a required SAN, `docs/TLS.md`). One
certificate shared by clusters of different names now stops the operator from
configuring the clusters it does not name: the operator log shows
`x509: certificate is valid for …, not <name>.<ns>.svc.<domain>`, and those
clusters' pods stay unconfigured (databases, schemas and replication are not
written). Before this release the operator configured its pods in plaintext,
so the mismatch went unnoticed. Give each cluster a certificate for its own
names: the Service name, and `*.<name>-headless.<ns>.svc.<domain>` for
in-cluster replication.

Binds as a data database's rootDN, as the replication identity and anonymous
binds keep working over `ldap://`. A cluster whose `olcDatabase={0}config` already
carries other `olcSecurity` factors keeps them.

### Backups become sets: the bucket layout changes (ADR-014)

Every backup taken after the upgrade is a set of objects, not one object:

```
before:  <prefix>/<cluster>/<database>/<timestamp>.ldif.gz
after:   <prefix>/<cluster>/<database>/<timestamp>/part-0001.ldif.gz …
         <prefix>/<cluster>/<database>/<timestamp>/manifest.json   (written last)
```

**Anything else that reads the bucket** (a copy job, a retention script, a
restore drill) sees the new layout. A set is complete once its `manifest.json`
exists; until then it is a backup in progress or an interrupted one. The parts
concatenated in name order are one gzip file of the dump, so
`cat part-*.ldif.gz | gunzip` replaces reading the single object. A tool that
selects objects by age keeps working; one that matches `*.ldif.gz` at the
database level does not.

Nothing else needs doing, and nothing restarts for this:

- **Backups taken before the upgrade still restore**, through a `backupRef` to
  their `SlapdBackup` or an `s3.key` naming the object. They carry no manifest,
  so the restore is not verified and says so: `Verified=False/SingleObject` on a
  `SlapdRestore`, `RestoreVerified=False/SingleObject` on a database restored
  through `bootstrapFrom`.
- **Retention** deletes the old single objects as before and the new sets by
  listing their prefix, manifest first, in a Job per expired backup
  (`<backup>-prune`) rather than from the operator pod: grant `s3:ListBucket`
  on the prefix if the bucket policy has only `s3:GetObject`, `s3:PutObject`
  and `s3:DeleteObject`.
- **A backup running during the upgrade** completes under the single-object key
  its Job was created with, and records no `sizeBytes`: its Job does not report
  one.
- **The restore preflight runs in a Job** and downloads the whole set before
  anything is scaled down, where it used to read the first entry in the
  operator pod: a large backup now takes as long as one download of the
  compressed dump to pass preflight. The Job runs in the restored cluster's
  namespace with the restore's credentials Secret, like the restore Jobs. A
  restore in its preflight while the operator is upgraded starts the Job on the
  next pass.
- **The operator pod no longer talks to the store** at all: the restore
  preflight, a finished backup's size and retention all run in Jobs. A network
  policy or bucket policy that granted the operator's namespace access to the
  store can drop it; the backup and restore Jobs' namespace keeps it.

### Backup credentials can come from a pod identity (ADR-014)

Nothing changes unless you set the new `storage` fields: a storage block that
sets none of them renders the same Jobs as before. Two things to know before
you do:

- **Apply the CRDs** (`make operator-crd-apply`): an older CRD prunes
  `credentialsSource`, `serviceAccountName`, `podLabels`, `podAnnotations`,
  `addressing` and `serverSideEncryption` silently, and the Jobs then run as
  before, with the Secret.
- **`credentialsSecretName` is now refused** next to `credentialsSource: aws`
  or `huawei-cce-pod-identity`: remove it when you switch. Stored objects are
  unaffected.

### A new CRD: `SlapdUser` (ADR-060)

This release adds the `slapdusers.ldap.chuck-chuck-chuck.net` CRD, and the
operator watches it from start. `helm upgrade` does not install a CRD the
release did not have before, so **apply the CRDs at every site before
upgrading the operator**:

```bash
make operator-crd-apply CONTEXT=<ctx>
```

Nothing else changes for a running mesh: no `SlapdUser` exists until you
create one, and no pod restarts for it. Declaring accounts:
[`docs/SERVICE-ACCOUNTS.md`](SERVICE-ACCOUNTS.md).

### `status.formedAt`, and `Degraded` where `Bootstrapping` was (ADR-061)

The `SlapdCluster` CRD gains `status.formedAt`. **Apply the CRDs before
upgrading the operator** (`make operator-crd-apply CONTEXT=<ctx>`, as above).
A stale CRD prunes the field on every write: the operator then never keeps the
record, and the phase behaves as before this release.

- **When it is set.** An existing cluster gets `formedAt` on its first pass
  after the upgrade in which every desired read-write pod is Ready, stamped
  with that time, not with when it really formed. Until then it reads as
  before.
- **What reads differently.** Once formed, a cluster short of Ready
  read-write pods is `Degraded`, also at zero. A formed cluster's one-pod
  restart, and the scale-up after a restore, now pass through `Degraded`
  instead of `Bootstrapping`. Anything that waited for `Bootstrapping` to end
  sees `Degraded` in those cases; anything that waits for `Running` is
  unaffected.
- **A TLS-held pass** writes the `Ready` condition now. A never-formed cluster
  whose StatefulSet exists with no Ready pod reads `Bootstrapping` (was
  `Degraded`); a formed one whose StatefulSet is gone reads `Degraded` (was
  `Bootstrapping`) (ADR-029 amendment 2026-12-17).
- **`slctl inspect`** has no `bootstrap` check any more; it prints
  `Formation: formed <time>` or `not yet formed`. A script that counted checks
  sees one fewer.
- **`PodsResponsive` and `ReplicationConverged` no longer keep a stale
  verdict.** A pass that takes no CSN readings writes both
  `Unknown/NoPodsQueried`, the message saying why; with replication off both
  are removed. A one-pod replicated cluster now has `PodsResponsive`, and its
  `ReplicationConverged` reads `Unknown/TooFewPods` for as long as it has one
  pod. A scale-up from one pod passes through `Unknown`, which resets the
  conditions' `lastTransitionTime`. No shipped alert selects `Unknown`
  (kube-state-metrics exports it as an absent series); a script that reads the
  CR and treats anything but `ReplicationConverged=True` as a problem now
  flags a healthy one-pod replicated cluster (ADR-030, ADR-008 amendments
  2026-12-17).

No pod restarts for this.

---

## v0.7.0 — one rolling restart, and a rebuilt pod stays read-only until its writes are back

### One rolling restart

An upgrade replaces every slapd Pod **once**, read-write and read-only: the pod
template loses the `<cluster>-startup-config` volume (ADR-056), and the
data-plane images move to 0.7.0 with the operator unless `spec.images` pins
them. Both land in the same roll (ADR-035). Nothing else in this release rolls
a pod.

### Before you upgrade any site, in this order

1. **Every site runs v0.1.1 or later, and no `externalPeers[].bindDN` names
   `cn=replication,<suffix>` of a slaptain peer** (ADR-027 step 4, below).
2. **Clear a stored `syncprovSessionlogSource: InMemory` and any
   `syncprovSessionlog`** (ADR-056, below); the new CRD refuses both.
3. **Check `externalPeers` (or the `SlapdMesh`) for sites that no longer
   exist.** A declared peer that never answers holds a rebuilt pod (ADR-036,
   below).
4. **Apply the CRDs** before upgrading the operator; Helm does not update them
   (the v0.6.0 entry below explains why, and how a skipped apply looks):

   ```bash
   kubectl apply --server-side --force-conflicts -f \
     https://github.com/chuck-chuck-chuck-net/slaptain/releases/download/v0.7.0/slaptain-crds.yaml
   ```

5. **At every site, check that every read-write pod's journal shows `minCSN`.**
   The roll is a restart, and a restart before that can crash slapd at every
   start until a write is logged (ADR-056, below):

   ```bash
   slctl ldapsearch --as config --pod <ordinal> -b cn=accesslog-<database> -s base minCSN
   ```

6. **Keep the data-plane images at the operator's version.** The read-only
   stamps, the refill marker and the session log source all come from the new
   init image.
7. **If you keep your own copy of the operator's RBAC**, replace it with the
   generated role (ADR-053, below).

### The legacy replication identity is retired (ADR-027 step 4)

The operator no longer creates `cn=replication,<suffix>` and no longer grants it
anything: the data database's `olcAccess` rule, the accesslog's rule and both
`olcLimits` exemptions now name only the node-local identity,
`cn=repl-<db>,cn=slaptain-auth`. Nothing rolls; the operator rewrites those
`cn=config` values live on its next pass over each pod.

#### Before you upgrade any site

**Every site must already run v0.1.1 or later.** v0.1.1 is the first release
whose stanzas bind as the node-local identity. A peer on v0.1.0 or earlier binds
as `cn=replication,<suffix>`, and after this upgrade that bind still succeeds and
then reads nothing — its replication from the upgraded site stops, and nothing
fails loudly: the consumer sees an empty refresh.

**Remove any `externalPeers[].bindDN` that names `cn=replication,<suffix>` of a
slaptain peer.** That pin was the advice for the ADR-027 migration window; left
in place it now has the effect just described. Leave `bindDN` set only for a
peer that is not slaptain (ADR-011), whose own bind account it names.

To find both, at every site:

```bash
kubectl get slapdcluster -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{": "}{.spec.replication.externalPeers[*].bindDN}{"\n"}{end}'
```

#### What is left behind

A cluster created before this release still holds `cn=replication,<suffix>` in
its data tree, at every site, because the entry is replicated data. The operator
does not delete it (ADR-026 R2: it is a write into state the operator does not
own). Without a grant it reads nothing — the accesslog is `by * none` for every
identity not named — so it is inert. Two things about it are still yours:

- **It still binds**, with whatever password it was created with, which is not
  the Secret's if you have rotated since. If your own `spec.acls` grant anything
  to authenticated users (`by users read`), it gets that.
- **Deleting it is safe** and is one write at one site; it replicates:

  ```bash
  slctl ldapdelete -n <ns> --database <db> 'cn=replication,<suffix>'
  ```

#### Restores

The restore preflight no longer compares the cluster's `replication-password`
with the backup. A restored pod replicates as its node-local identity, converged
from the target's own Secret, so the backup has no say in it, and a backup taken
before this release restores into a cluster with a different password without
complaint. `skipReplicationPasswordCheck` on `bootstrapFrom` and `SlapdRestore`
is deprecated and has no effect; leave it or remove it, both apply.

### A database with no history on its pod starts read-only (ADR-036)

Nothing changes for a running cluster at the upgrade: every existing database
is writable and is never gated again.

From then on, a data database that has no history on its pod starts with
`olcReadOnly: TRUE`: on a rebuilt pod, on a pod that lost its data volume, and
after a restore. The operator releases it once every copy that may remember the
pod's writes has answered and none is ahead; on a new cluster that is within
the pass that creates the database. While a pod is held it serves reads and
refuses writes, and `AuthorshipRecovered` on the `SlapdDatabase` says why.

- **Apply the CRDs** (`make operator-crd-apply`): `SlapdDatabase` gains
  `status.authorshipHolds`.
- **Keep the init image at the operator's version.** The init container and
  the restore Job write the read-only stamp for a lost data volume and for a
  restore. An init image pinned to an older tag does not: such a pod starts
  writable, and a restore says so in the Job log.
- **A declared peer that never answers holds a rebuilt pod.** Check
  `externalPeers` (or the `SlapdMesh`) for sites that no longer exist before
  you upgrade.

### An interrupted refill restarts from empty, and a held pod serves no full refresh (ADR-036)

A pod stopped while it refills from its peers used to come back missing the
entries it had written, for good, with every CSN check green
([SLAPD-BEHAVIOUR.md](SLAPD-BEHAVIOUR.md#a-pod-stopped-while-it-refills-from-its-peers-loses-entries-for-good)).
Now the init container marks a data directory it finds empty, and at a later
start wipes a marked database that is still held, data and journal, so the
refill starts again from empty. While held, the data database refuses every
replication identity and runs with `olcDbNoSync` off; the release lifts both.

Nothing rolls for it, and nothing changes for a database that is not held.

- **Upgrade the operator and the init image together.** The init container
  writes markers only when the operator states `consumer-only: false` in the
  `<cluster>-database-dirs` ConfigMap, which an older operator does not; an
  older init image writes no marker and no hold clause.
- **A database already held at the upgrade** gets the clause on the
  operator's next pass. A pod that is mid-refill at the upgrade is not marked
  until its next start finds its directory empty; do not stop it until it is
  released.
- **Peers retry a held pod.** Their logs show refused searches
  (`noSuchObject`) against it until it is released; that is expected.
- **A backup taken from a held pod** reports `SourceSuffixHealthy=False`
  (`SuffixMissing`). The copy is partial; take the backup from another pod.

### The journal is the session log, set at pod start (ADR-056)

The startup-only class goes. Every delta-syncrepl database takes its session
log from its own journal, set by the init container at every pod start;
`spec.tuning.writeTimeout` converges live.

#### Before you upgrade any site

**Clear a stored `syncprovSessionlogSource: InMemory` and any
`syncprovSessionlog`.** The new CRD refuses both. With validation ratcheting
(on by default since Kubernetes 1.30) an update that leaves such a field as it
is still passes; without it, every update of that object is refused, the
operator's own finalizer write included. Either way the value is not
applied: the database gets its journal, and `TunablesConverged` reads `False`,
reason `SessionlogSourceUnavailable`, naming the field until you clear it. To
find them:

```bash
kubectl get slapddatabase -A -o json | jq -r '.items[]
  | select(.spec.replication.syncprovSessionlogSource == "InMemory"
           or .spec.replication.syncprovSessionlog != null)
  | "\(.metadata.namespace)/\(.metadata.name)"'
```

Then remove the fields (`kubectl edit`, or your source of truth), and **apply
the CRDs** (`make operator-crd-apply`).

#### What the upgrade does

- **One roll per cluster.** The pod template loses the
  `<cluster>-startup-config` volume, so each StatefulSet rolls once (ADR-035).
  At that start the init container sets the source on every delta-syncrepl
  database that lacks it and removes an in-memory log beside it.
- **`<cluster>-startup-config` is deleted** by the operator, and
  `StartupConfigConverged` disappears from SlapdCluster and SlapdDatabase.
- **`spec.tuning.writeTimeout`, if set, is written live** to every pod and
  needs no restart from here on.

#### After the upgrade: adding a database needs a restart

A database created after a pod started has no session log on that pod until
the pod restarts, and the operator does not restart it. Whoever adds a
database, or enables replication on a running cluster, restarts the cluster's
read-write pods afterwards, one at a time, per site
(`kubectl rollout restart statefulset/<cluster>`), **once every read-write
pod's journal shows `minCSN`**, which ordinarily follows from one write made
after all sites have synced. A restart before that can crash slapd at every
start until a write is logged (ADR-056 decision 8 says why and how to check).
The upgrade's own roll sets the source on every existing database, so it needs
no further restart. It is itself a restart, so the same check applies before
it: a site that has taken no write since its initial sync has journals without
`minCSN`.

#### Keep the data-plane images at the operator's version

A cluster that pins its images (`spec.images`) to a release before this one
rolls on the operator upgrade with the old init image, which finds no table and
changes nothing: its databases keep the in-memory log an older operator created
and get no journal source until the images move, which is a second roll.

#### What is left alone

A `deltaSync: false` database may carry an `olcSpSessionlog` an older operator
wrote. It is live and harmless, and nothing touches it.

### The operator's role grants less, and can be confined (ADR-053)

Nothing changes at the upgrade for a chart install: the operator still watches
every namespace, and nothing it does needs a verb it lost. `watchNamespaces` is
new and empty (`charts/operator/README.md`).

The chart's ClusterRole is now rendered from the operator's own RBAC markers,
and it changes in three places:

- **Secrets: `get`, `list`, `watch`, `create`, `patch`.** `delete` and `update`
  are gone; no code uses either.
- **`slapdmeshes`, `slapdrestores`: `get`, `list`, `watch`.** `create`,
  `update`, `patch` and `delete` are gone; the operator only reads both kinds
  and writes a SlapdRestore's status, which is a separate grant.
- **`slapdmeshes/status`: `get`, `patch`, `update`** is added.

**If you maintain your own copy of the operator's RBAC** — rendered once and
kept, or written for an install without the chart — replace it with the
generated role, `operator/config/rbac/role.yaml` (the chart's copy is
`charts/operator/files/manager-role.yaml`). A copy that keeps the removed verbs
grants more than the operator uses.

---

## v0.6.0 — one rolling restart, pods that spread, and a default checkpoint

### Apply the CRDs before upgrading the operator

`helm upgrade` does **not** update CustomResourceDefinitions — they are
cluster-scoped and shared between releases, so Helm declines to own them, and
`--skip-crds` only turns the install off; no flag updates an existing one.
Apply them yourself, then upgrade:

```bash
kubectl apply --server-side --force-conflicts -f \
  https://github.com/chuck-chuck-chuck-net/slaptain/releases/download/v0.6.0/slaptain-crds.yaml
```

`--force-conflicts` is required, not defensive: Helm installed the CRDs as the
field manager `helm`, so a plain server-side apply refuses with `conflict with
"helm": .spec.versions`. Forcing hands the schema to `kubectl`, which is the
correct outcome — Helm skips an existing CRD on install and never touches one on
upgrade, so nothing takes it back.

**Skipping this does not fail — and in this release it fails invisibly.** The API
server prunes fields the CRD does not know about without an error: `kubectl apply`
reports success and the field is simply absent. Against a 0.5.0 CRD that drops
all of `spec.placement`, so no spread constraint is generated and no pod moves —
which is **exactly what the next section tells you to expect**. The failed
upgrade and the successful one look identical from the outside. Check the CRD
rather than the pods:

```bash
kubectl get crd slapdclusters.ldap.chuck-chuck-chuck.net \
  -o jsonpath='{.spec.versions[0].schema.openAPIV3Schema.properties.spec.properties.placement}'
```

An empty result means the old CRD is still installed. Re-apply it, then re-apply
your CRs — pruned values are gone from the stored object and have to be sent
again.

### One rolling restart, for two reasons

Two changes in this release touch the slapd Pod template — the default spread
constraint that comes with `spec.placement`, and the cache labels the operator
now stamps on what it creates. They land together, so each StatefulSet replaces
its Pods **once**, not once per change. Expect one rolling restart of the
read-write StatefulSet and, where `readReplicas > 0`, one of the read-only
StatefulSet. Upgrade one site at a time and let each finish rolling. ADR-035
permits an operator upgrade to change the pod template once; this is the release
doing it on purpose.

**Nothing moves.** Every pod comes back on the node it was already on: its PVC is
`ReadWriteOnce` on local storage, the PV's node affinity admits exactly one node,
and the new constraint is soft, so the scheduler has one choice and takes it. "We
added spreading and nothing moved" is the correct outcome.

While a StatefulSet rolls:

- The `<name>-write` Service can move off a Pod that has not been replaced yet,
  because the operator does not see unlabelled Pods and counts them as not ready.
  It settles once the roll completes.
- A backup, restore or mkdir Job that the old operator started
  reports its failures without Pod detail.

### Pods are spread across nodes by default (ADR-043)

`spec.placement` arrives (ADR-043), and with it one thing the operator now
generates for a cluster that says nothing: a single topology spread constraint
per fleet — `maxSkew: 1` over `kubernetes.io/hostname`,
`whenUnsatisfiable: ScheduleAnyway`, selecting that fleet of that cluster
alone. Read-write pods spread among read-write pods, read-only among read-only.

#### Nothing to set, unless you already manage scheduling yourself

If you place slapd pods through something outside the `SlapdCluster` — a
mutating webhook, a scheduler plugin, a policy engine — the generated
constraint is now one more input to that decision. Switch it off explicitly:

```yaml
spec:
  placement:
    topologySpreadConstraints: []     # an EMPTY LIST, not an absent key
```

The empty list means "no constraint". Leaving the key out means "the operator's
default" — the two are deliberately different answers, and the Helm charts
carry the distinction.

#### Verifying

Nothing in the CR status reports what placement resolved to. Read the
StatefulSet:

```bash
kubectl -n <ns> get statefulset <cluster> \
  -o jsonpath='{.spec.template.spec.topologySpreadConstraints}' | jq .
```

Full guide, including what a spread cannot express and why the default is
`ScheduleAnyway`: [`PLACEMENT.md`](PLACEMENT.md).

### The operator caches only labelled objects (ADR-044)

The Pod template of every StatefulSet gains `app.kubernetes.io/managed-by: slaptain`
and `ldap.chuck-chuck-chuck.net/cluster: <cluster name>`, which is the other half of
the roll above.

Services, StatefulSets and ConfigMaps get the labels on the first reconcile,
before anything rolls.
`<name>-config-password` gets them too, because the cluster owns it.
Nothing else you created is written to.
The operator reads every unlabelled Secret it needs straight from the API server,
which costs one request per read.
To have such a Secret cached, label it yourself:

```bash
kubectl -n <namespace> label secret <secret> ldap.chuck-chuck-chuck.net/cluster=<cluster name>
```

Use `multi_cluster` as the value for a Secret several clusters use,
such as the peer kubeconfigs or a shared S3 Secret.

That includes `<database>-credentials`.
The operator cannot tell one it generated from one `scripts/mesh-share-credentials.sh` created,
so it labels neither.

### The data database gets a syncprov checkpoint, and it is on by default (ADR-045)

One default moves. Every **replicated data** database whose `SlapdDatabase` does
not declare `syncprovCheckpoint` gets `olcSpCheckpoint: 100 10` written to its
syncprov overlay. (The *accesslog* database's checkpoint is a different
attribute on a different overlay and is unchanged at `1 1`; v0.5.0 covers it.)

#### What it does to a running mesh

`olcSpCheckpoint` is a converged `cn=config` attribute, and `cn=config` is
node-local, so the operator writes it to every pod individually at its next
reconcile of that database. **No pod is restarted and no StatefulSet is
rolled** — nothing about a pod template changes. The write is one `modify` per
pod per database against a live slapd, on a path that was verified
live-modifiable before this attribute was converged at all.

It reaches overlays that already exist, which on an upgraded cluster is all of
them: `ensureSyncprovTunables` searches one level under each data database for
the syncprov overlay and uses the DN the server gives it, on every reconcile,
whether or not the same pass created the overlay.

A database that **already declares** `syncprovCheckpoint` is untouched — an
explicit value is used verbatim, as it always was.

#### What reports what while it happens

Nothing goes False. There is no condition for this attribute and none is added:
the write either succeeds, or the database's reconcile fails and says so in the
operator log and on the usual `SlapdDatabase` conditions, as any `cn=config`
convergence failure does.

To watch it land:

```bash
slctl ldapsearch --as config -b cn=config \
  '(objectClass=olcSyncProvConfig)' olcSpCheckpoint
```

Run it per pod with `--pod <ordinal>`; it is node-local state, so a value on
one pod says nothing about the next.

#### What it costs

One modify of the suffix entry in the **data** environment per 100 writes — 1 %
— and nothing at all in the accesslog environment: `syncprov_checkpoint` sets
`o_dont_replicate`, and `accesslog_response` skips such operations, so the
journal never sees it and ADR-037's write path is untouched.

#### To decline it

```yaml
spec:
  replication:
    syncprovCheckpoint: none
```

That writes no `olcSpCheckpoint` at all and restores the pre-0.6.0 behaviour.
Know what you are restoring: without a checkpoint an unclean stop leaves the
database's `contextCSN` on disk stale, or absent entirely, and the startup
repair upstream documents for that case does not run on back-mdb —
`FIND_MAXCSN` is gated `!SLAP_DBCLEAN(be)` and back-mdb sets that flag
unconditionally. A replicated pod heals itself on its first inbound cookie. A
**non-replicated** one has no such path: it comes back with a `contextCSN`
regenerated ahead of its own content, and will discard those entries if a peer
ever replays them.

Any explicit value is used verbatim. `1 1` — the accesslog database's value —
is not recommended here and not forbidden; see
[TUNING.md](TUNING.md#both-syncprov-checkpoints-default-on-and-not-to-the-same-value).

---

## v0.5.0 — the default slapd image becomes PURE, and `spec.images.select` replaces pinning by tag

Two changes to how a cluster gets its data-plane images. The second is the one
that changes what runs.

### `spec.images.select` — say what you need, not what it is called

```yaml
spec:
  images:
    select:
      storageFormat: lmdb1.0   # what can open your volumes
      flavour: pure            # whether you run slaptain's patches
```

It drives **both** the slapd and slapd-init images from one declaration, so
ADR-021's "pin both or neither" stops being a rule you can violate. An explicit
`spec.images.slapd.tag` still wins and is used verbatim — the selector picks a
build, it does not take a pin away from anyone who wants one.

Unset is `lmdb1.0` + `pure`, which resolves to the operator's own tag with no
suffix. **Nothing about a rendered pod template changes**: the image string an
unpinned cluster gets is the same string it got before this field existed.

### The default image is now the PURE build — this DOES change the binary

The unsuffixed tag used to carry slaptain's behaviour patches. It now carries
the pure build: the same upstream OpenLDAP 2.7.1, from the same packaging fork,
with none of our patches (ADR-040 decision 2). The patched pair moves to
`<tag>-ol2.7.2-slaptain`.

The tag string does not change, so an unpinned cluster rolls onto a different
binary on operator upgrade without its pod template looking any different.
`slapd -VV` is how you tell which you are running: a pure build reports
`2.7.1-0+pure<N>`, a patched one `2.7.1-0+slaptain<N>`.

**Who is affected.** Only clusters using `spec.rotation` with a
phase-staggering mode (`PurgeAndWrite`, the default, or `PurgeOnly`). The phase
is a third value of `olcAccessLogPurge` and is ours, not upstream's, so a pure
slapd refuses it: the operator writes the two-field value, the journal stays
bounded, and the pods purge in step instead of on the rotation grid. It is
reported, not silent — `AccesslogPurgeConverged=False/PurgePhaseUnsupported`.

Rotation's `WriteOnly` mode needs no patch and is unaffected. So is every
cluster not using rotation at all.

**What to do, if you use a phase-staggering rotation mode.** Say so before you
upgrade:

```yaml
spec:
  images:
    select:
      flavour: slaptain
```

That resolves to the patched pair and keeps today's behaviour. It rolls the RW
pods once, as any image change does.

**Why the default moved.** Nobody should have to run a patched slapd in
production to use slaptain, and until now everybody did without being told.
Running our patches is now a deliberate act, which is also what gives the
rotation a real two-act opt-in: turn the feature on, *and* ask for a build that
can express it.

### The data database's session log is sourced from the journal by default

`spec.replication.syncprovSessionlogSource` unset now means `Accesslog` where
it meant `InMemory`. The in-memory session log does not survive a restart, so a
consumer reconnecting after one falls outside the window and takes a full-DIT
refresh it did not need. The journal is already on disk and already written.

**This lands gradually, not at upgrade, and that is the part to plan for.** The
attribute is startup-only (ADR-034): writing `olcSpSessionlogSource` to a
running slapd is a double free in every released version, so the operator never
writes it over LDAP. It reaches `cn=config` only through the init container's
offline convergence at pod start.

So after upgrading, every database will report

```
StartupConfigConverged=False/RestartRequired
```

naming the pods that have not restarted yet. **That is expected and is not an
error** — the condition exists to say a restart is outstanding. Nothing
restarts the pods for you, deliberately: restarting a provider fleet is a
topology event at every peer. Each pod picks the change up at its next restart.

Until then the pod keeps running its in-memory log, which is exactly what it
did before, so there is no window in which it has neither.

**To keep the old behaviour**, say so by name:

```yaml
spec:
  replication:
    syncprovSessionlogSource: InMemory
```

`syncprovSessionlog: 0` still means "no session log at all", and the new
default does not override it.

### The accesslog database gets a syncprov checkpoint, and it is on by default

Every accesslog DB's syncprov overlay now carries `olcSpCheckpoint: 1 1`. The
operator converges it on every reconcile, so it reaches overlays that already
exist — which is all of them: the attribute has never been written before.

**Why this is on rather than offered.** A log DB's `contextCSN` is written only
by a checkpoint or a clean shutdown, while its `minCSN` is durable from the
first write carrying a serverID the log has not seen. An unclean stop between
those two leaves `minCSN` naming a serverID `contextCSN` has never heard of,
and the pod then refuses **every** consumer of that log, permanently, with
`sync cookie is stale`. That is upstream's ITS#9398, fixed in no release, and
it is the failure this project has hit most often.

**What it costs**, measured on a load harness as its own arm: no throughput and
no latency cost — 270,277 ops/s at p99 16.9 ms. Replication stays current up to
**255,903 ops/s**, where the same setup without the checkpoint stays current to
roughly 7% higher before replication lag reaches one second.

That is a ceiling moving at a quarter of a million operations per second, not a
problem replicating: a checkpointed accesslog replicates normally, and if you
are nowhere near those rates this costs you nothing measurable. Measured on
bare metal with fast local storage. **Slower or shared storage is not
measured**, and if your write path is storage-bound this is the knob to look at
first.

**To opt out:**

```yaml
spec:
  replication:
    accesslogSyncprovCheckpoint: none
```

That removes the attribute and restores the pre-0.5.0 behaviour — including the
ITS#9398 exposure. Any explicit value is used verbatim, but **do not tune the
ops half above 1**: the checkpoint has to fire on the log entry's own operation
so that `contextCSN` reaches disk before `minCSN` gains the new serverID. A
larger value reopens the window between two adjacent operations, which is what
the `100 5` control measured storming.

---

## v0.4.0 — ADR-024 R6: `accesslogPurge` becomes an object, and a stored string stops the operator

`SlapdDatabase.spec.replication.accesslogPurge` was a two-token string,
`"7+00:00 1+00:00"`. It is now an object — `{enabled, retention}` — because the
interval half of that string belongs to the cluster, not the database (ADR-024 R6,
ADR-037). The new form is documented in [TUNING.md](TUNING.md).

**Clear the old value on every stored object BEFORE you upgrade.** A new apply of
the string form is refused with a clear message. An object *already in etcd* is not,
and that is the hazard: the CRD upgrade is accepted without a word, and the stored
string then fails to decode into the Go type.

The failure does not stay with the object that caused it. Measured against a real API
server (envtest, k8s 1.37, the pre-change CRD upgraded in place, one legacy object
alongside healthy ones):

- a typed **read** of the legacy object fails —
  `json: cannot unmarshal string into Go struct field
  DatabaseReplicationConfig.spec.replication.accesslogPurge of type
  v1alpha1.AccesslogPurgeConfig`;
- a typed **list** fails with the same error — per namespace and cluster-wide — so
  every healthy `SlapdDatabase` in the result set goes with it;
- the operator's **cache never syncs** `SlapdDatabase` (`WaitForCacheSync` still
  false after 20 s);
- `kubectl` and any unstructured read keep working throughout, showing the stored
  string verbatim.

The operator's informer lists `SlapdDatabase` cluster-wide, so **one un-rewritten CR
in any namespace stops `SlapdDatabase` reconciliation for the whole cluster**, and
nothing in the symptom points at the CR responsible.

### The order

```bash
# 1. Find every SlapdDatabase still storing the string form, at EVERY site.
kubectl get slapddatabases -A -o yaml | yq '
  .items[] | select(.spec.replication.accesslogPurge | tag == "!!str")
  | .metadata.namespace + "/" + .metadata.name + "  " + .spec.replication.accesslogPurge'

# 2. Clear the field on each one. Clearing, not rewriting: under the OLD CRD the
#    field is still typed string, so patching in the object form is rejected
#    ("spec.replication.accesslogPurge in body must be of type string").
kubectl patch slapddatabase <name> -n <namespace> --type=merge \
  -p '{"spec":{"replication":{"accesslogPurge":null}}}'

# 3. Upgrade the CRDs and the operator as usual.

# 4. Set the retention you want, now that the schema can hold it. Unset is the
#    operator's 7-day default, so step 4 is optional.
kubectl patch slapddatabase <name> -n <namespace> --type=merge \
  -p '{"spec":{"replication":{"accesslogPurge":{"retention":"168h"}}}}'
```

Also move the interval, if you were relying on the one the string carried: it is now
`SlapdCluster.spec.accesslogPurge.interval` (or derived from `spec.rotation`), and an
unset one means the operator's 24h default.

### If you upgraded first

Nothing needs restoring and no data is at risk. The repair is step 1 followed
directly by step 4 — `kubectl` still reads and writes these objects, only the typed
decode fails, and the merge patch into the object form is accepted and clears the
decode immediately (measured: the typed list was clean on the very next call).

---

## v0.3.0 — ADR-028 amendment: the serverID stride becomes hex (100 → 16)

**There is no upgrade path, and this is the one entry in this file that says
so.** A site's `serverIDBase` is derived as `serverIDIndex × 16` instead of
`× 100`, so every pod of every site but index 0 would change its `olcServerID`.

`olcServerID` is stamped into every CSN a pod has ever written, and `contextCSN`
is a vector keyed by it. Renumbering a running pod leaves its entire history
filed under the old sid — which then sits in every peer's vector forever without
advancing — and starts a fresh lineage at zero. Nothing detects this and nothing
repairs it.

And the operator **will** write it. `ensureServerIDs` converges `olcServerID`
per pod on every reconcile (ADR-017), comparing the derived value against the
live one and `Replace`-ing when they differ — which until now was a no-op for
any correctly-booted pod, because the derivation never moved. It moves here. So
on an existing mesh the new operator renumbers the pods, once, silently, and
there is no undo.

Do not upgrade a live multi-site mesh across this release:

- **a single-site cluster at index 0** is unaffected — base 0 either way;
- **a standalone cluster** with a hand-set `spec.replication.serverIDBase` is
  unaffected: that field is a bare integer, is not derived, and any value in
  `0..4094` remains legal (ADR-011's 101-104 / 201-204 layout included);
- **a multi-site mesh at indices ≥ 1** must be rebuilt, not upgraded. The change
  was taken deliberately while every deployment was a recreatable lab.

Also new, and worth checking before you apply a mesh: `spec.ridLayout.podsPerSite`
is now capped at **15**. A site's pod ordinal 15 would take the serverID that is
the next site's base. The chart refuses it at render time and the API server at
admission.

Why it was done at all: a serverID is read in exactly one place, the `#sid#`
field of a CSN, and slapd renders that field as three hex digits. Under the
decimal stride the numbers everyone reasoned in were not the numbers anyone
could read — site 1 pod 0 was 101, shown as `065`. At stride 16 it is `011`.
See ADR-028's amendment of 2026-10-05.

---

## v0.3.0 — ADR-031: RIDs become coordinates (`ridBase` → `ridSegment`)

`spec.replication.ridBase` is gone. Each `SlapdDatabase` now declares
`spec.replication.ridSegment`, and every syncrepl RID on every pod is renumbered
once.

**Convert by dividing by 100:** `0` stays `0`, `100` becomes `1`, `200`
becomes `2`.

That conversion preserves your existing numbering, and because the `ridBase`
convention started at `100`, a converted mesh usually begins at segment 1 and
leaves **segment 0 unused**. Segment 0 is perfectly legal — it owns rids 1..20
at the default layout; it is `rid` 0 that is reserved, not the segment. Losing
it costs one segment of 49 and nothing else, so reclaim it only if you want to,
and only by renumbering deliberately.

Everything below was measured on a three-site, 12-pod, 2-database lab mesh,
upgrading `v0.2.2` to the ADR-031 build.

### What the renumber costs

- **one `cn=config` write per pod per database** — 8 per site, counted in the
  operator logs, no repeats;
- **no pod restart** — all 12 pod UIDs, `restartCount` and `startTime`
  unchanged;
- **no full refresh** — 0 empty-cookie refreshes across 9 RW pods; every
  consumer resumed incrementally with its full CSN vector. Sync position is
  keyed on SID and a RID is only a local handle, so changing one loses nothing;
- **no interruption to writes** — 24 canaries written at rotating sites
  throughout the window, all present everywhere afterwards;
- **never a short stanza set** — polled every 12 s, every sample held either
  the old four RIDs or the new four, never fewer.

Three sites converged **~20 s** after the new operator started. The whole
procedure took **64 s**.

### The order — follow it exactly

```bash
# 1. Scale every operator to 0, at EVERY site, before touching anything else.
kubectl --context=<ctx> -n slaptain-system scale deploy/slaptain --replicas=0

# 2. Apply the new CRDs.
make operator-crd-apply CONTEXT=<ctx>

# 3. Convert your manifests (ridBase → ridSegment, ÷100) and apply them.

# 4. Upgrade the operator — this scales it back up.
make operator-helm-install CONTEXT=<ctx> GIT_TAG=<tag> SITE_NAME=<site>
```

**Upgrade `slctl` too.** A pre-ADR-031 `slctl inspect` reports two confident
failures against a *correctly* upgraded cluster —
`syncrepl-stanza-count: 4 stanzas (want 2)` and
`external-syncrepl: missing stanza for site-N` — because it reads a status
field this release removed. The stanzas are fine; the tool is stale. Rebuild it
with `make build-slctl` before you use it to judge the upgrade.

### Why step 1 is not optional

Step 4 applies the CRDs itself, so it is tempting to skip step 1. Do not. If
the **old** operator is running against the **new** CRD — which it is, from the
moment the CRDs land until the new pod is ready — two things happen, both
silent, and they compound:

- **Colliding RIDs.** The API server prunes `ridBase` **on read**; no write is
  needed. The old operator sees it absent, falls back to base `0` for *every*
  database, and writes the same RIDs for all of them. slapd accepts a duplicate
  RID without a word.
- **Severed cross-site replication.** `status.externalPeerStatuses[].discoveredAddresses`
  no longer exists either, so the old operator's cluster controller fails its
  status patch on every pass. Status freezes, the database controller reads no
  peer addresses from it, and it writes stanza sets **with no cross-site links
  at all** — one site dropped from four stanzas per database to two.

Measured on a live site: **complete within 24 s** of the CRD apply, with
controller errors starting at 3 s. Throughout, the `SlapdCluster` reported
`phase: Running` and every peer reported `Synced`, while a write at one site no
longer reached the severed one. **The only signal that catches it is
`slctl inspect`**, where `rid-uniqueness` and `external-syncrepl` both fail.

**If you hit it, finish the documented procedure.** Recovery is automatic and
complete: the stanzas are rewritten correctly and the writes missed during the
severance back-fill. No manual repair.

### If you forget to convert

Every write path refuses. Nothing is silently pruned on the way in:

```
# kubectl apply
strict decoding error: unknown field "spec.replication.ridBase"

# kubectl apply --server-side, and helm upgrade
.spec.replication.ridBase: field not declared in schema
```

The charts refuse a duplicate `ridSegment` before rendering anything. The
operator refuses one again at reconcile, and also refuses a segment outside the
layout's range (`RIDSegmentOutOfRange`) — withholding that database's stanzas
rather than writing a short set, which under `olcSyncRepl`'s atomic replace
would be a deletion.

### Reading the new numbers

With the default layout (`podsPerSite: 8`, `maxSites: 12`, so `M = 20`):

```
rid = 1 + segment·M + offset
offset <  8   →  a pod at your own site, at that ordinal
offset >= 8   →  your link to the site whose serverIDIndex is offset − 8
```

Segment 1 is therefore `21, 22, 23` for local pods and `29, 30, 31` for links
to sites 0, 1, 2. **These mean the same thing at every site in the mesh**,
which the old scheme's `151` — "the first peer in *my* list" — did not.

`slctl rid decode <rid>` does this for you, offline or against a cluster.

### Changing `ridLayout` later

`SlapdMesh.spec.ridLayout` sets `podsPerSite` and `maxSites`. Changing it
renumbers the mesh and costs exactly what this upgrade costs — measured at
**8 s** to renumber and ~1 s to revert, zero restarts, zero full refreshes.

Set it in one values file and apply it unchanged everywhere: it is mesh-scoped,
and two sites running different layouts would decode the same RID differently
with nothing to detect the disagreement.

### Not yet verified

- **Upgrading sites one at a time.** All three were upgraded in lockstep. A RID
  is pod-local and peers need no agreement about each other's numbers, so a
  mixed-version mesh should be safe — but that is reasoned, not measured.
  **Until it is, upgrade all sites together.**
- **A large directory.** The renumber has only been measured at fixture size.
  "No full refresh" is the claim most worth re-checking where a refresh would
  actually hurt.
