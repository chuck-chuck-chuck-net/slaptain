# Slaptain Test Suite

Resources for deploying and testing the `slapd` LDAP server.
All commands run from the **project root**.

---

## Quick start

Assuming the operator is installed and a TLS certificate exists in the namespace (see
[One-time prerequisites](#one-time-prerequisites)):

```bash
# Deploy: SlapdCluster (operator) + SlapdDatabase / SlapdSchema test resources
make cluster-helm-install testing-apply

# Test
make e2e-run

# Tear down
make testing-delete cluster-helm-uninstall
```

The all-in-one wrapper is **not** the same: `./tests/e2e.sh all <kube-context>`
deploys the whole bundle from `charts/slapd-mesh` — mesh, cluster, databases and
schemas from one values file — which is what a real deployment looks like since
ADR-028. See [How a site is deployed](#how-a-site-is-deployed-adr-028). The
`make` targets above are the quicker inner loop against `charts/slapd`
and a `kubectl apply` of the fixtures, and stay useful for iterating on a single
site.

---

## One-time prerequisites

### TLS certificate

`slapd` requires a TLS secret in the target namespace. Run once per namespace (idempotent —
skips silently if the secret already exists):

```bash
make gencert
```

Creates the `slaptain-testing` namespace if needed and generates the `slapd-tls` Secret.

### Operator

```bash
make operator-helm-install
```

### Helm values

Both `tests/e2e.sh` and `make cluster-helm-install` pass
`tests/values.slapd-persistent.yaml` automatically — no env-var knob.

## Deploy test resources

Test fixtures (`SlapdDatabase`, `SlapdSchema`, `SlapdUser`, `slapd-test-passwords` Secret)
are plain manifests under `tests/resources/example/`. `tests/e2e.sh` turns the three CR
kinds into `charts/slapd-mesh` values and applies only the plain manifests with `kubectl`;
the `make` targets apply the directory as-is:

```bash
make testing-apply    # kubectl apply tests/resources/$TEST_RESOURCES/
make testing-delete
```

`TEST_RESOURCES` defaults to `example` in both `tests/e2e.sh` and the root Makefile's
`testing-apply`. Set it to `lab` for the
internal lab variant (see `tests/resources/lab/` for SOPS-encrypted secrets used there),
or to `storm-repro` for the ITS#9398 reproduction fixture — a copy of `example` whose
`accesslogPurge` is 5 minutes instead of 2 days (used by `tests/e2e-storm-repro.sh`,
see "ITS#9398 storm reproduction" below).

---

## Run the e2e tests

```bash
./tests/e2e.sh all <kubectl-context> [more-contexts...]
```

One context = single-site mode; two or more = multi-site mode with full
external-peer mesh.

### A full run

No single switch turns on every scenario; each gated class has its own
variable. A full mesh run, from a `lab.yaml` that carries the sites, the
registry, the replication network and a `faults:` block (so `POD_ROUTED` and
`E2E_NODE_ACCESS_IPS` stay off the command line):

```bash
# e2e.sh deploys images, it does not build them; this pushes every flavour
make push REGISTRY=<registry>

E2E_SCALEUP=1 E2E_BACKUP=1 E2E_RESILIENCE=1 E2E_SCALE=1 \
  E2E_SUITE_TIMEOUT=180 \
  ./tests/e2e.sh all <ctx1> <ctx2> <ctx3>
```

- `E2E_EXTERNAL_REPL` is set for two or more contexts. With `faults:` and
  `E2E_BACKUP=1`, the partition spec runs too (see Partition specs below).
- `E2E_SUITE_TIMEOUT` defaults to 60 minutes, too short with every gate on;
  180 is a margin, not a measured duration.
- `E2E_WATCH_NAMESPACES=1` adds the ADR-053 specs, but confines the operator
  for the whole run, so every other spec then runs against the confined
  install rather than the default cluster-wide one. Add it deliberately.
- Each a run of its own:
  - **Purge rotation** (`E2E_ROTATION=1`) needs the patched slapd pair, so
    the run adds `SLAPD_TAG_SUFFIX=-ol2.7.2-slaptain` and every spec runs on
    that build instead of the default.
  - **Migration** has its own script, `tests/e2e-migration.sh`.

The script provisions NodePort Services for `slapd`, each RW pod, and each RO
pod, each with `ldap` and `ldaps`, exports `LDAP_ADDR` / `E2E_NODE_IP` /
`E2E_POD_NODEPORT_BASE` / `E2E_RO_POD_NODEPORT_BASE` (and their `ldaps`
counterparts `E2E_POD_TLS_NODEPORT_BASE` / `E2E_RO_POD_TLS_NODEPORT_BASE` /
`E2E_LDAPS_NODEPORT`) for the Go test process, runs `go test ./tests/e2e`,
then tears the NodePorts down. The NodePorts are 30389/30636 for `slapd`,
30400+/30420+ for RW pods and 30410+/30430+ for RO pods
(`NODEPORT_*` to move them); a cluster sharing the node must leave them free. There is no `kubectl port-forward` and no
in-cluster runner Job — both were retired in favour of NodePorts.

The suite resolves the LDAP base DN from the primary `SlapdDatabase` CR's
`spec.suffix` (and asserts the rootDSE advertises it) — no domain env var
needed. It reads the CR rather than picking the first `dc=` naming context
because the fixture declares two data databases, and `namingContexts` order is
slapd's business.

**A slapd container that restarted fails the suite.** A slapd that crashes is
restarted in place by the kubelet and looks healthy again within seconds, so
the suite counts restarts of every container named `slapd` in the test
namespace (both fleets, and any cluster a spec creates, such as
`slapd-restore`). It checks at the end of `BeforeSuite`, after every spec and
in `AfterSuite`; a restart fails that node with a message that starts
`slapd container restarted on <pod>`, gives the restart count and the last
exit (code, reason, signal, time), and saves the current and the previous
container's log under `E2E_ARTIFACT_DIR` (`slapd-restart-<time>/`). A pod
that was deleted and recreated has a new UID and starts from zero restarts,
so deleting pods is not a restart. A spec that restarts the slapd container
itself on purpose carries `Label("restarts-slapd")`; its restarts are logged
instead. No spec does today. A second `test` run on the same setup fails at
`BeforeSuite` while any slapd container still carries a restart; recreate
that pod, or set the fixture up again.

### Node access (NodePort reachability)

The runner reaches those NodePorts at an address the script calls the *node
access IP*, which defaults to each node's Kubernetes `InternalIP`. On dual-homed
clusters that default can be wrong: if the `InternalIP` sits on a network with no
north-south path to the runner (e.g. a routed replication network chosen as the
primary node network), the reachable address is a secondary NIC that Kubernetes
does not register and therefore cannot be auto-discovered. Supply it explicitly:

```bash
# single-site
E2E_NODE_ACCESS_IP=<reachable-node-ip> ./tests/e2e.sh test <context>

# multi-site (one entry per context)
E2E_NODE_ACCESS_IPS="<ctx1>=<ip1> <ctx2>=<ip2>" ./tests/e2e.sh all <ctx1> <ctx2>
```

Rather than riding these on every invocation, describe the lab once in a
**lab config file**: `<repo-root>/lab.yaml` (gitignored — it carries internal
addresses; `E2E_CONFIG=<path>` overrides the location). See `lab.yaml.sample`
for the schema. Unknown keys are ignored, so the file can carry more than the
suite reads. The file supplies lab facts — site
contexts (used as the default context list when the command line names none),
per-site `nodeAccessIP`, registry, namespaces, replication network mode — and
never per-run knobs (`GIT_TAG`, `SLAPD_TAG_SUFFIX`, `E2E_*` gates). Environment
variables always win over file values. `./tests/e2e.sh config` prints the
resolved configuration without touching any cluster.

This affects only how the *runner* reaches NodePorts (and the IPs the TLS cert is
SAN'd for). Cross-site replication peer URIs keep using the node `InternalIP`,
since they must ride the (cross-site-routed) replication network, not the
site-local internal one.

### Fixture

`e2e.sh` deploys a single SlapdCluster in the testing namespace
(`slaptain-testing` by default) using `tests/values.slapd-persistent.yaml`:
3 RW pods + 1 RO replica, replication enabled, config/data/accesslog PVCs.
Per ADR-013, persistent storage is mandatory; the `persistence.enabled`
field was removed from v1alpha1.

**Setup bootstraps the session logs.** The operator creates the fixture's
databases on running pods, so no pod has its journal session log yet, and a pod
restarted before its journal logged a write crashes (ADR-056 decision 8).
`e2e.sh setup` therefore ends by running the gated `fixture-bootstrap` spec
(`E2E_FIXTURE_BOOTSTRAP=1`, `sessionlog_bootstrap_test.go`): one write per
journal-backed database at the first site, `minCSN` on every RW pod of every
site, then a restart of each RW pod one at a time. `test` alone never runs it.
The post-suite gates (below) run after it.
A new spec that creates a cluster or database with a journal and then asserts
anything calls `bootstrapSessionlog` for it; a spec that rebuilds or restores a
fixture pod calls `rebootstrapFixturePods` for it before it ends.

The data-loss-recovery test simulates per-pod storage loss with
`kubectl delete pod + pvc`, exercising ADR-012's case-2 contract (single pod
loses its volumes, syncrepl restores the DIT from surviving peers).

**Two replicated databases.** `tests/resources/example/` declares
`database.yaml` (`example-db`) *and* `database2.yaml` (`example-db2`), both at
`deltaSync: true` with distinct `ridSegment`s. That is the shape ADR-019 is about:
with one cluster-shared `cn=accesslog`, every write to one database kicks the
other database's consumers into a permanent full-DIT refresh while the cluster
reports itself healthy. `tests/e2e/accesslog_test.go` covers it in the standard
suite (not gated, `--ginkgo.label-filter=accesslog` to run it alone):

1. **structural** — one `cn=accesslog-<db>` per replicated database at
   `/accesslog/<db>`; `logbase` ≡ `olcAccessLogDB` ≡ log `olcSuffix`; no two
   databases share a log; no legacy `cn=accesslog` remains.
2. **behavioural** — sustained writes to one database produce no
   `delta-sync lost sync` in any pod's log while the other settles. Needs
   slapd's sync debug (`spec.logLevel` bit 16384; the fixture's 16640 has it),
   and is scoped to the write window by per-pod log byte offsets. **This is the
   spec that proves the mechanism.**
3. **convergence** on both databases across all RW pods — a guard only. It stays
   green against a shared log, because a shared log still converges: by whole-DIT
   reload. A green convergence run is not evidence that the defect is absent.
4. **ADR-020** — anonymous read of a log is denied, a read as the node-local
   `cn=repl-<db>,cn=slaptain-auth` succeeds, and the rootDSE still advertises both logs.

Specs skip themselves when the resource set declares a single database
(`DB2_CR_NAME` unset). Adding the second database raises the default-suite
runtime; that is expected.

On multi-site runs the second database's credentials Secret is pre-created
**shared across sites** exactly like the first one's (distinct password pair,
same mechanism): a consumer presents its own site's password to the remote
pod's node-local `cn=repl-<db>,cn=slaptain-auth`, which that site converges
from its own Secret (ADR-027), so the password must be identical mesh-wide. It was not shared
before 2026-09-13, which — together with the cluster-level `ExternalPeer.bindDN`
binding every database's external stanzas as the *first* database's identity —
left db2's cross-site replication silently dead for 19 days; see
`docs/reconcile-loop-fixes.md` (2026-09-13). The e2e no longer sets
`bindDN`/`bindPasswordSecretName` on peers at all: the operator derives the
per-database identity, and `external_replication_test.go`'s "every replicated
database converges cross-site" specs guard both halves (per-database marker
writes in both directions, plus a remote bind as each database's replication
identity).

**Session log (ADR-022, ADR-056).** `tests/e2e/sessionlog_test.go` (standard
suite, label `sessionlog`) asserts that no RW pod's *data* DB syncprov overlay
carries an in-memory `olcSpSessionlog`, and that every RW pod whose init
container started after that overlay was created (its `createTimestamp`)
carries `olcSpSessionlogSource` naming the database's own journal. A pod that
predates its database is named in the output and not failed: its source arrives
at its next restart, the administrator's step (ADR-056 decision 8). On a fresh
fixture every pod predates its database, so the spec then asserts the opposite
on all of them, no source at all, which fails if anything sets the source live.
A database without a journal carries neither attribute. A second spec asserts
that no accesslog DB's syncprov carries a session log — the placement rule is
the load-bearing half of ADR-022.

**An interrupted refill (ADR-036, amendment of 2026-12-11).**
`tests/e2e/refill_interrupted_test.go` (label `refill-interrupted`, in the
`resilience` tier) writes `E2E_REFILL_ENTRIES` entries (default 5000) and a
witness entry on `slapd-1`, waits until every read-write pod of every site
holds them, destroys `slapd-1`'s three volumes and the pod, and deletes the
rebuilt pod again with a grace period of 0 as soon as a port-forward reads
some of the entries on it and not all. The count at the kill is printed
(`REFILL: … killed holding N of M`); a first reading that finds every entry
fails the spec, since that kill would test nothing. It then samples the rebuilt
pod's `olcReadOnly` and its count every 2 s and requires: every entry and the
witness back on it, every other read-write pod on every site still holding
them, no reading of a released database that was short, `AuthorshipRecovered`
True, the hold clause stored verbatim as the first `olcAccess` while held, and
gone after the release, with `olcDbNoSync` back to what an unheld pod runs.
The peers are read through each site's per-pod NodePorts; `e2e.sh` passes
their node addresses as `E2E_PEER_NODE_IPS`.

**The write timeout (ADR-056 decision 5).** `tests/e2e/write_timeout_test.go`
(standard suite, label `write-timeout`) sets `spec.tuning.writeTimeout: 60s` on
the fixture cluster and reads `olcWriteTimeout: 60` back from `cn=config` on
every pod, read-only ones included, with pod UIDs, container restart counts and
StatefulSet revisions unchanged; then clears the field and reads the attribute
gone, again with no restart. It restarts nothing and leaves the field as it found
it; run it alone with `E2E_LABEL_FILTER=write-timeout`. Red against the previous
operator, which set the value only at a pod's next start.

**The control channel over TLS (ADR-058).** `tests/e2e/control_channel_test.go`
(standard suite, label `control-channel`) needs the fixture's TLS, which is on by
default. It asserts `ControlChannelEncrypted=True/VerifiedTLS` on `slapd`. Then,
on every pod, read-write and read-only, it asserts that a plaintext bind as
`cn=admin,cn=config` is refused with `confidentialityRequired` (13), while the
same bind succeeds over `ldaps` and after StartTLS on a fresh connection. It restarts and writes nothing; run it alone
with `E2E_LABEL_FILTER=control-channel`. Red against images from before
ADR-058: the old init container leaves the plaintext bind working, and the old
operator publishes no such condition.

**The formation record (ADR-061).** `tests/e2e/formation_test.go` (standard
suite, label `formation`) creates a one-pod replicated cluster of its own with
one replicated database. Once its pod is Ready it expects `Running`,
`status.formedAt` set, `PodsResponsive=True`, and waits for
`ReplicationConverged=Unknown/TooFewPods`. It then pins
`spec.images.slapd.tag` to a tag no registry holds: the cluster must read
`Degraded`, not `Bootstrapping`, with `formedAt` unchanged and `PodsResponsive`
not `True`. Restoring the images and deleting the stuck pod (#45) brings it back
to `Running` with the same `formedAt`. It deletes its cluster, database and PVCs;
run it alone with `E2E_LABEL_FILTER=formation`. Red against an operator without
#122: no `formedAt`, no `PodsResponsive` at one pod, and `Bootstrapping` where
`Degraded` is expected.

**Service accounts (ADR-060).** `tests/e2e/slapduser_test.go` holds three
`Ordered` containers, each cleaning up after itself (the SlapdUsers and Secrets
it labels `e2e.slaptain/slapduser`, and its own `ou=slapduser-*` subtree):

- **`slapduser`** (standard suite, ungated): create; adopt a hand-made entry
  (same `entryUUID`, an unlisted attribute kept); change an attribute and remove
  one listed with no values; rotate the Secret *without* touching the SlapdUser,
  picked up by the five-minute resync alone (budget `authConvergenceBudget`, 8
  min), the old password refused on every pod and exactly one journal write;
  rotate with `previousKey` (both bind, emptying it revokes the old one);
  three witnessed reconciles of a converged entry write nothing; `ensure:
  absent` deletes on every pod, deleting the resource leaves the entry; one DN
  in two spellings gives both `DuplicateDN` and no write until one is deleted; a
  missing parent waits for the 30 s retry; a missing Secret or an empty key
  writes nothing. Run it alone with
  `E2E_LABEL_FILTER='slapduser && !ppolicy && !multisite'` (`slapduser` alone
  selects all three containers), about 15 min.
- **`slapduser && ppolicy`** (standard suite, ungated): loads `ppolicy`
  (`olcModuleLoad`) and adds the overlay on every pod, read-write and read-only,
  and removes the overlay at the end. The `olcModuleLoad` value stays: slapd
  2.7 refuses to delete one online (`80 cannot delete olcModuleLoad`), so it
  lives until the pod's config volume is rebuilt, which is harmless with no
  overlay and no data using the schema. The cleanup asserts no overlay is left
  and `olcModuleLoad` is as it was plus at most that one value. Skips if the fixture already has a
  ppolicy overlay, and on a multi-site run, where the policy entries would
  replicate into sites that do not load ppolicy. Asserts a hard cut-over, `OverlapUnavailable` with no write,
  `MustChangePolicy` with no write, and `PolicyUndetermined` under a scoped rule
  until `pwdPolicySubentry` is listed. About 7 min.
- **`slapduser && multisite`** (gated like `external-replication`: needs
  `E2E_EXTERNAL_REPL=1` and at least two sites in `E2E_SITES`, which `e2e.sh`
  sets on a multi-site run): the same SlapdUser and Secret at every site. A
  rotation applied at every site at once settles with at most one password write
  per site, counted in each site's journal and attributed by the CSN's serverID;
  Secrets that differ between sites leave the later sites at
  `ForeignWriteRecent` and nothing written over a ten-minute watch with a poke
  every two minutes; a creation race at every site leaves one entry with the
  same content and `entryCSN` on every pod. The race is provoked by parking the
  SlapdUser at every site behind a missing Secret, then creating the Secret and
  poking at every site at once, on fresh DNs up to five times until more than
  one site's add is logged; the attempts are recorded (label `creation-race`). The race's `entryUUID` per pod, the
  `delta-sync lost sync` / `switching to REFRESH` lines and each site's
  conditions are *recorded* as report entries, not asserted: ADR-060 leaves them
  open. About 25 min.

"No write" is read twice: the entry's `entryCSN` on every pod, and the change
journal on a read-write pod (`cn=accesslog-<db>`, read as the `cn=config`
admin). Every spec that asserts zero journal writes also shows the journal
counting a write the spec caused.

**ITS#9398 no-storm assertion.** `dataloss_recovery_test.go` also
asserts that fewer than 50 `sync cookie is stale` lines follow the PVC-loss
recovery across all RW pods (needs the `stats` log bit, 256 — the fixture's
16640 has it; the spec skips loudly otherwise). On OpenLDAP 2.7.1 (the plain
image tags) this is ~0. Honesty note: the assertion has never been observed
red — fresh clusters don't develop the dormancy the storm needs, and even the
engineered reproduction produced only isolated, self-healing staleness (see
ADR-021 and the section below). It is a 2.7-regression tripwire; its threshold
separates measured isolated staleness (3) from the measured storm (thousands).

**ITS#9398 refresh-storm gate (post-suite).** After a green suite, `e2e.sh`
builds `slctl` from the checkout and runs its `accesslog-mincsn` check on every
site: on each RW pod's accesslog databases, every `minCSN` sid must appear in
`contextCSN`. A missing one means that pod refuses every consumer of the log
with `sync cookie is stale`, forever, while CSN convergence reads green
(docs/ITS-9398-STORM-SIGNATURE.md). One sample per site: a firing sample is
conclusive and ends the run red; a clean one only means clean now. Unlike the
log-line count above, this one has been observed red: on 2026-10-11 a full
three-site run went 104/0 with one pod storming the whole time.

**Fixture service accounts (ADR-060), gated after every run.** The fixture's
service accounts are `SlapdUser`s next to their `SlapdDatabase`
(`tests/resources/<set>/database.yaml`), delivered through `charts/slapd-mesh`'s
`slapdUsers`, so every site carries the same one; the password is a key of
`slapd-test-passwords`, and the parent OU stays in the seed. No account is
seeded with a password hash. `run_tests` runs the gated `fixture-accounts` spec
(`E2E_FIXTURE_ACCOUNTS=1`, `fixture_accounts_test.go`) next to the two gates
above, so it runs after every suite and at the end of `setup`, where it is the
wait the readpw specs rely on. For every fixture `SlapdUser` (label
`app.kubernetes.io/name=slapd-mesh`) at every site it wipes the status, so the
verdict comes from a reconcile that starts then, and waits up to 5 minutes for
`Ready=True/Converged`, `PasswordInSync=True/InSync`, a bind with the Secret's
password on every pod, one `entryCSN` on every pod of every site, and
`modifyTimestamp` equal to `createTimestamp` on every pod. slapd sets both
timestamps from the add's CSN and replaces `modifyTimestamp` on every modify,
replication carries both, and no spec writes a fixture account: a moved
`modifyTimestamp` is a finding. The failure names the account, the site, the pod
and both timestamps.

### Env vars

| Env var | Default | Description |
|---|---|---|
| `NAMESPACE_TESTING` | `slaptain-testing` | Testing namespace |
| `E2E_CONFIG` | `<repo-root>/lab.yaml` if present | Lab config file (site inventory, registry, network mode). Env vars win over file values. Schema: `lab.yaml.sample` |
| `SLAPD_TAG_SUFFIX` | *(empty — OpenLDAP 2.7.1)* | Appended to the slapd/slapd-init image tags only (operator/toolkit untouched). `-ol26` deploys the legacy OpenLDAP 2.6 pair (ADR-011 interop / ADR-021). |
| `OPERATOR_NAMESPACE` | *(set by script; `slaptain-system`)* | Where `charts/operator` is installed. The RBAC specs read the operator's service account off the Deployment there. |
| `E2E_WATCH_NAMESPACES` | *(unset)* | Set to `1` to install the operator confined to `NAMESPACE_TESTING` (`charts/operator` `watchNamespaces`, ADR-053) and run the `watch-namespaces` specs. Applied at `setup`. See "Operator RBAC specs" below. |
| `E2E_UNWATCHED_NAMESPACE` | `adr053-unwatched-e2e` | The namespace the `watch-namespaces` specs create, use as the one the operator does not watch, and delete. `teardown` removes a leftover. |
| `E2E_LABEL_FILTER` | *(unset — full suite)* | Ginkgo label filter to run a subset, e.g. `accesslog`, `sessionlog`, `write-timeout`, `resilience` (the dataloss container), `external-replication`. |
| `E2E_SUITE_TIMEOUT` | `60` | Suite ceiling in minutes (`--ginkgo.timeout`; `go test` gets five more). Raise it for a run that enables every gated scenario at once. |
| `E2E_NODE_ACCESS_IP` | *(node `InternalIP`)* | Single-site override for the address the runner uses to reach NodePorts (+ cert SAN). Set when the `InternalIP` isn't reachable from the runner. |
| `E2E_NODE_ACCESS_IPS` | *(node `InternalIP`)* | Multi-site map, e.g. `"<ctx1>=<ip1> <ctx2>=<ip2>"`. Per-context form of `E2E_NODE_ACCESS_IP`. |
| `LDAP_ADDR` | *(set by script)* | `<node-access-ip>:<nodeport>` — required when invoking `go test` directly |
| `E2E_REFILL_ENTRIES` | `5000` | Entries the `refill-interrupted` spec writes on the pod it rebuilds; large enough that the refill can be stopped in the middle. |
| `E2E_SITES` | *(set by script, multi-site only)* | Every site as `name\|kubeconfig\|node-address`, space-separated, in context order (the shape of `E2E_BOOTSTRAP_SITES`), for specs that act at each site themselves: the `slapduser && multisite` specs. The kubeconfigs are temporary files removed when the run ends. |
| `E2E_PEER_NODE_IPS` | *(set by script, multi-site only)* | Every peer site's node access address, space-separated, for specs that read each peer pod through its per-pod NodePort. |
| `E2E_RESILIENCE` | *(unset)* | Set to `1` to enable the warm-restart resilience test |
| `E2E_BACKUP` | *(unset)* | Set to `1` to enable the S3 backup/restore tests. `e2e.sh test` then deploys `tests/resources/versitygw.yaml` (a lean Apache-2.0 S3 server — not minio) and runs `backup_test.go` + `restore_test.go`. The restore spec spins up a second single-replica `slapd-restore` cluster and exercises the scale-to-0 restore machine. See `docs/BACKUP.md`. |
| `E2E_REMOTE_ROOT_PW` | *(set by script from the remote cluster)* | Multi-site only: the **remote** site's `cn=config` admin password. Each SlapdCluster auto-generates its own `<name>-config-password`, so unlike the database credentials (which `e2e.sh` pre-creates identically everywhere) it is not shared — the suite's `rootPW` is the local site's and cannot bind `cn=admin,cn=config` remotely. Without this the cross-site diagnostics fail with `Invalid Credentials` and never dump the remote syncrepl stanzas. |
| `DB2_CR_NAME` / `DB2_SUFFIX` / `DB2_CREDENTIALS_SECRET` | *(set by script from `database2.yaml`)* | Second replicated `SlapdDatabase`. Unset for resource sets with only one database, which makes `accesslog_test.go` skip. |
| `E2E_ARTIFACT_DIR` | `<repo-root>/e2e-debug` | Where a restarted slapd container's logs are saved (see "A slapd container that restarted fails the suite"), and where a failing `replication-converged` spec saves every pod's full slapd log, and the previous container's log for a pod whose slapd restarted. The default is the directory the CI workflow uploads. The same failure prints, per pod and replicated database, `contextCSN`, the suffix `entryCSN`, the journal's `contextCSN`/`minCSN`, the `cn=Monitor` syncrepl instances and the slapd restart count. |
| `E2E_SCALEUP` | *(unset)* | Set to `1` to enable the standalone → HA transition test (`scaleup_test.go`). Spins up a second `slapd-scaleup` cluster (replicas=1, replication off, custom schema, seeded entry), then flips it to replicas=2 + `replication.enabled=true` and asserts runtime convergence: schema on the new pod, pod-0 becomes a provider (modules/overlays added live), replication both directions, `olcServerID` `[1]` → `[1 2]`. No extra infrastructure needed. See `docs/reconcile-loop-fixes.md` (2026-07-15) and the ADR-003 amendment. |

**Readpw ACL tests** require plaintext passwords for the readpw service accounts. The suite
reads them from the `slapd-test-passwords` Secret (`readpw-*` keys), which is provided by
`tests/resources/example/readpw-secret.yaml`; the account `readpw-<name>` names is
`uid=<name>,ou=<READPW_OU>,<suffix>`, a fixture `SlapdUser` whose `secretRef` names the same
key. Tests skip gracefully when keys are absent.

**Monitor specs** (`tunables_test.go`, `E2E_LABEL_FILTER=monitor`; ungated) check
that every pod, RW and RO, has a `cn=Monitor` readable by the node-local
replication identities and closed to everyone else. They also check that
nothing writes to the monitor database at rest (90 s observation window;
run it alone with `monitor-at-rest`) and that every operator-managed mdb
database exposes `olmMDB*` statistics. **The `olmMDB*` spec is red by design on
a cluster that was upgraded rather than recreated, until its pods restart.**
back-mdb attaches a database's statistics only if the monitor database existed
when that database was opened, and on an upgraded cluster every database
predates its monitor database (ADR-033 amendment 2026-10-08).

**The exporter sidecar is on in the fixture.** `tests/e2e.sh` renders
`cluster.monitoring.enabled: true` into the mesh values (`E2E_MONITORING=0` renders
`false` — to show the sidecar spec red, or to watch the opt-in roll), so every run deploys
the ADR-033 Surface 3 sidecar and every spec runs against a monitored pod shape.
`spec.images.exporter` is pinned to the exporter image built for the run, because
the operator's compiled-in default names a released exporter version that a
development build may not have published yet. `monitor_sidecar_test.go` (`E2E_LABEL_FILTER=monitor-sidecar`,
also selected by `monitor`; ungated) asserts on every RW and RO pod: an
`exporter` container Running with zero restarts, the pod Ready, and
`GET :9330/metrics` through the API server's pod proxy answering 200 with the
curated families of ADR-033 decision 4: `openldap_up 1`,
`openldap_exporter_{dials,binds}_total{result="ok"}`, one representative of every
curated group (operations by `op`, connections, threads, waiters by `direction`,
sent traffic, the start time), no upstream-shaped family and no `dn` label, and
`openldap_mdb_*` for every SlapdDatabase suffix (plus each replicated database's
`cn=accesslog-<db>` on RW pods). The expected suffixes come from the CRs, not
from the pod. The whole judgement of a scrape is one pure function,
`exporterContractProblems`. Against a cluster with
monitoring off the spec is red at the missing container.

**Operator RBAC specs** (`watch_namespaces_test.go`) ask the API server, by
SubjectAccessReview, what it allows the account the operator's Deployment runs
as (ADR-053). Each refusal is paired with a grant the operator has, so a review
for the wrong account cannot pass.

- `operator-rbac` (ungated): the account may `get` Secrets in the test namespace
  and may neither `delete` nor `update` them. Red against a `charts/operator`
  from before ADR-053, which granted both.
- `watch-namespaces` (gated `E2E_WATCH_NAMESPACES=1`, which also confines the
  install): the account is refused Secret `get` and `list` in
  `E2E_UNWATCHED_NAMESPACE`, and a SlapdCluster plus SlapdDatabase applied there
  get no StatefulSet, no generated Secret, no finalizer and no status for 60 s.
  Red against a cluster-wide install, where the generated Secret appears within
  milliseconds and the StatefulSet within seconds. The test namespace itself is
  the positive half: the whole suite runs against the confined operator.

```bash
E2E_WATCH_NAMESPACES=1 ./tests/e2e.sh all <context>
```

---

## Backup and restore tests

The S3 backup/restore tests (`backup_test.go`, `restore_test.go`) are gated by
`E2E_BACKUP=1` and skipped by default. They use **versitygw**
(`ghcr.io/versity/versitygw`, Apache-2.0) as a lean in-cluster S3 target — *not*
MinIO — deployed from `tests/resources/versitygw.yaml` (ephemeral `emptyDir`,
bucket pre-created).

```bash
# All-in-one (deploys versitygw, runs the gated specs):
E2E_BACKUP=1 ./tests/e2e.sh test <context>
```

- **backup** — creates a `SlapdBackup` against versitygw and asserts it reaches
  `Completed` with a `status.path` object key.
- **restore** — creates a source backup, then a fresh single-replica
  `slapd-restore` cluster with `SlapdDatabase.spec.bootstrapFrom`, waits for the
  cluster-coordinated scale-to-0 → `slapadd` → scale-up machine to finish, then
  verifies the restored DIT (via a NodePort the spec creates) matches the source.
  Covers restore-into-a-fresh-cluster only; in-place restore into a populated
  cluster is a deferred feature (ADR-014).

Lab-iteration tip: pin images to an already-pushed tag with `GIT_TAG=<tag>` for
`./tests/e2e.sh setup <context>` (run setup once, then re-run `test`). See
`docs/BACKUP.md` for the full feature guide.

---

## Partition specs

One spec of ADR-036 needs the local site cut off from every other site. It
runs on a mesh only (`E2E_EXTERNAL_REPL=1`, which `tests/e2e.sh` sets for two or
more contexts) and only when `lab.yaml` carries a `faults:` block (schema in
`lab.yaml.sample`): `tests/e2e.sh` hands the local site's `cutOff` command and
`heal` to the suite as `E2E_FAULT_CUTOFF_LOCAL` and `E2E_FAULT_HEAL`. Without
either, it skips itself and says why. It proves the cut from the
operator's side (every peer `Unreachable`) before relying on it, and heals it
in its cleanup whatever happened.

- **`restore_authorship_test.go`** (`E2E_LABEL_FILTER=restore-authorship`, also
  needs `E2E_BACKUP=1`) — a site restored in place while cut off is held,
  refuses a write, and gets back the entries written after the artifact once
  the cut heals.

---

## Cross-cluster replication tests

These tests verify bidirectional delta-syncrepl between two independent SlapdClusters
running in **separate Kubernetes clusters** (siteA and siteB). They are gated by
`E2E_EXTERNAL_REPL=1` and skipped by default in `make e2e-run`.

### Topology

```
┌─────────────────────────────┐         ┌─────────────────────────────┐
│  siteA (local cluster)      │         │  siteB (remote cluster)     │
│                             │         │                             │
│  operator (+ Multus)        │         │  operator (+ Multus)        │
│  SlapdCluster "slapd"       │ ◄─────► │  SlapdCluster "slapd"       │
│    replicas: 3              │ syncrepl│    replicas: 3              │
│    externalPeers:           │         │    externalPeers:           │
│      - name: site-b         │         │      - name: site-a         │
│        discovery:           │  Multus │        discovery:           │
│          kubeconfigSecret:  │ ◄─────► │          kubeconfigSecret:  │
│            name: siteB-kc   │  or URI │            name: siteA-kc   │
│                             │         │                             │
│  test resources             │         │  (data replicates in)       │
└─────────────────────────────┘         └─────────────────────────────┘
         ▲                                         ▲
         │                                         │
         └────── test runner (your workstation) ───┘
```

The test runner runs on your workstation. It connects to siteA via `LDAP_ADDR`
(NodePort, set by `e2e.sh`) and to siteB via `E2E_REMOTE_LDAP_ADDR`
(also a NodePort).

Cross-site connectivity modes:

| Mode | How peers are addressed | When to use | Exercised by `e2e.sh`? |
|---|---|---|---|
| **Pod-routed** (ADR-016) | discovery via the remote k8s API, `network.mode: pod-routed` | pod network natively routed across sites; peers via primary pod IP, no Multus/NAD | yes — `POD_ROUTED=1` |
| **Dynamic discovery** (Multus, ADR-007) | discovery via the remote k8s API, `network.mode: multus` | dedicated Multus network; the operator reads net1 IPs | yes — `MULTUS_NETWORK=<nad>` (untested on the mesh path) |
| **Static podAddresses** | `externalPeers[].podAddresses: [IPs]` | Multus without remote API access; manual IP management | **no** |
| **URI (NodePort/LB)** | `externalPeers[].uri: ldaps://host:port` | no Multus, a single endpoint per site | **no** |

The last two are hand-configured shapes with no `SlapdMesh` expression — a mesh
describes *sites* and reaches them through their API servers — so they left the
suite with the hand-wired path (MESH-PLAN Phase 7). The operator still supports
both; nothing in the suite covers them any more. A multi-site `e2e.sh` run
without `POD_ROUTED` or `MULTUS_NETWORK` is refused up front rather than
quietly producing a cluster with no peers.

**Selecting the transport in `e2e.sh`** (multi-site, i.e. ≥2 contexts):

```bash
# Pod-routed (ADR-016) — 3-site example. E2E_NODE_ACCESS_IPS gives the runner a
# reachable node IP per site (see "Node access" above); cross-site peers are
# discovered as primary pod IPs automatically.
POD_ROUTED=1 \
  E2E_NODE_ACCESS_IPS="<ctx1>=<ip1> <ctx2>=<ip2> <ctx3>=<ip3>" \
  ./tests/e2e.sh all <ctx1> <ctx2> <ctx3>

# Multus:   MULTUS_NETWORK=infra/replication-net ./tests/e2e.sh all <ctx1> <ctx2>
```

### How a site is deployed (ADR-028)

There is one deployment path and no flag selects it. `e2e.sh` installs
`charts/slapd-mesh` — the `SlapdMesh`, the `SlapdCluster`, the `SlapdDatabase`s
and the `SlapdSchema`s — with **one generated values file applied unchanged at
every site**, and the operator derives each site's `serverIDBase`, its external
peers, the network mode and the trust wiring from the mesh plus its own
`siteName`.

```bash
POD_ROUTED=1 ./tests/e2e.sh all <ctx1> <ctx2> <ctx3>
```

What that means in practice:

- **One chart, one values file.** The file is built once per run and its path
  and `sha256` are logged, so there is no doubt about whether the sites really
  got the same bytes.
- **Nothing per-site in it.** No `serverIDBase`, no `externalPeers`, no network
  block on the cluster. A cluster that sets one of them alongside `meshRef` is
  refused outright with `MeshResolved=False`, and `e2e.sh` waits on that
  condition before waiting on the StatefulSet — a cluster that cannot resolve
  its mesh reconciles *nothing*, so the symptom would otherwise be an
  unexplained missing StatefulSet.
- **The single per-site input is the operator's `siteName`**, passed to
  `charts/operator` in `setup_foundation`. The names are logical and
  positional — the Nth context becomes `site-N` — so the public fixtures can
  name the founder without naming anybody's kube contexts, and the fixture
  works against any lab.
- **The fixtures are the same files.** `tests/resources/<set>/*.yaml` stays the
  single source of truth: `build_mesh_values` reads those CRs and transforms
  them into chart values (`{name, spec}`, minus `clusterRef`, which the chart
  pins; `SlapdUser`s become `slapdUsers`). Non-CR manifests — the readpw
  Secret — are still applied with `kubectl`.
- **Peers are named after mesh sites**, so their CA and kubeconfig Secrets are
  `site-N-ca` and `site-N-kubeconfig`: a peer's name is the directory component
  of its CA mount path and therefore ends up in every external stanza's
  `tls_cacert`. `./tests/e2e.sh config` prints the resolved names.
- **`serverIDIndex` is the context's position minus one**, so site-1/2/3 get
  serverID bases 0/16/32, whose pods read `001`../`011`../`021`.. in a CSN.
  That the number is stable is a hard requirement, not a nicety: `olcServerID`
  is baked into every CSN a pod has written (MESH-PLAN hazard 2). The fixture
  is created fresh every run, which is why it could adopt the hex stride at
  all (ADR-028 amendment 2026-10-05).

Multi-site needs a **discovery** transport (`POD_ROUTED=1` or
`MULTUS_NETWORK=…`) — see the table above for what that leaves uncovered.

Anything that needs to know whether the cluster has external peers must go
through `clusterExternalPeerNames` (`helpers_test.go`) rather than read
`spec.replication.externalPeers`: on a mesh-driven cluster that field is empty
by design, so reading it directly makes a guard skip a spec that should run, or
makes a spec pass while asserting nothing. Three guards and one vacuous pass
were found that way when the mesh path first ran.

**Peer removal** is covered by `external replication > removing a site from the
SlapdMesh removes that peer's syncrepl stanza` (label `mesh-peer-removal`). It
drops the last mesh site from the `SlapdMesh`, asserts that exactly that peer's
stanza disappears from every RW pod while the survivors' stanzas stay, then
restores the site and waits for the stanza to come back. Dropping the *last*
site matters: an external peer's RID is keyed on the peer site's declared index
(ADR-031), so removing
one in the middle renumbers the peers after it. The spec restores the mesh from
a `DeferCleanup` too, so a failed assertion does not leave the rest of the run
wired a site short.

### Prerequisites

Both clusters need to exist and be reachable from your workstation. The setup below uses
`KUBECONFIG` to switch between clusters. All commands run from the **project root**.

#### 1. Shared credentials

Both clusters must use the **same LDAP domain** and the **same admin + replication passwords**.
The simplest approach: create a credentials secret with known passwords, and reference it
via `credentialsSecretName` in the Helm values.

```bash
# Create identical credentials on both clusters.
for KUBECONFIG in ~/.kube/config-siteA ~/.kube/config-siteB; do
  export KUBECONFIG
  kubectl create namespace slaptain-testing --dry-run=client -o yaml | kubectl apply -f -
  kubectl create secret generic slapd-credentials \
    -n slaptain-testing \
    --from-literal=admin-password=<ADMIN_PW> \
    --from-literal=root-password=<ROOT_PW> \
    --from-literal=replication-password=<REPL_PW> \
    --dry-run=client -o yaml | kubectl apply -f -
done
```

Then set `credentials.existingSecret: slapd-credentials` in both sites' Helm values (or
add it to `tests/values.slapd-persistent.yaml`).

#### 2. TLS certificates with cross-trust

Each site needs its own TLS cert **and** the other site's CA cert:

```bash
# Generate TLS certs for each site (run once per site).
KUBECONFIG=~/.kube/config-siteA make gencert
KUBECONFIG=~/.kube/config-siteB make gencert

# Extract CA certs.
kubectl --kubeconfig=~/.kube/config-siteA -n slaptain-testing \
  get secret slapd-tls -o jsonpath='{.data.ca\.crt}' | base64 -d > /tmp/site-a-ca.crt
kubectl --kubeconfig=~/.kube/config-siteB -n slaptain-testing \
  get secret slapd-tls -o jsonpath='{.data.ca\.crt}' | base64 -d > /tmp/site-b-ca.crt

# Create cross-trust secrets: siteA gets siteB's CA and vice versa.
kubectl --kubeconfig=~/.kube/config-siteA -n slaptain-testing \
  create secret generic site-b-ca --from-file=ca.crt=/tmp/site-b-ca.crt \
  --dry-run=client -o yaml | kubectl --kubeconfig=~/.kube/config-siteA apply -f -

kubectl --kubeconfig=~/.kube/config-siteB -n slaptain-testing \
  create secret generic site-a-ca --from-file=ca.crt=/tmp/site-a-ca.crt \
  --dry-run=client -o yaml | kubectl --kubeconfig=~/.kube/config-siteB apply -f -
```

#### 3. Expose LDAP services

Each site's LDAP must be reachable from the other site over the network. The exact
method depends on your infrastructure:

- **NodePort**: `kubectl expose svc/slapd --type=NodePort --name=slapd-external`
- **LoadBalancer**: set `service.type: LoadBalancer` in values
- **VPN/direct routing**: if your clusters share a flat network, ClusterIP may suffice

The URI used in `externalPeers` must resolve from inside the slapd pod (not from your
workstation). The URI in `E2E_REMOTE_LDAP_ADDR` must be reachable from your workstation.

Example with NodePort (assuming siteB node IP is `10.0.1.50`, NodePort is `30636`):

```yaml
# siteA values: point at siteB
replication:
  enabled: true
  externalPeers:
    - name: site-b
      uri: "ldaps://10.0.1.50:30636"
      tlsSecretName: "site-b-ca"
```

```yaml
# siteB values: point at siteA
replication:
  enabled: true
  externalPeers:
    - name: site-a
      uri: "ldaps://10.0.0.50:30636"
      tlsSecretName: "site-a-ca"
```

Note on bind credentials: leave `bindDN`/`bindPasswordSecretName` **unset** for
a slaptain↔slaptain mesh. The operator derives the bind identity per database —
`cn=repl-<db>,cn=slaptain-auth` with that database's own `replication-password` — so
every replicated database binds as its own identity (ADR-019 amendment
2026-09-13; a single peer-level value can be right for at most one database).
The fields are the override for a *foreign* source with its own bind account
(ADR-011; see `tests/e2e-migration.sh`): when set they win verbatim, and
`bindPasswordSecretName` points to a Secret containing a `password` or
`replication-password` key.

**Alternative: Dynamic discovery with Multus (recommended)**

Instead of manually specifying `uri` or `podAddresses`, configure the operator to discover
remote pod IPs automatically over the replication network:

```yaml
# siteA values: discover siteB pods via remote k8s API
replication:
  enabled: true
  network:
    multusNetwork: infra/replication-net
  externalPeers:
    - name: site-b
      discovery:
        kubeconfigSecret:
          name: siteB-kubeconfig     # Created by scripts/mesh-authorize-peers.sh
      tlsSecretName: "site-b-ca"
      # bindDN/bindPasswordSecretName unset: per-database identity derived
```

Provision the kubeconfig Secrets:

```bash
./scripts/mesh-authorize-peers.sh \
  -n slaptain-testing \
  siteA=https://192.168.99.1:6443 \
  siteB=https://192.168.99.2:6443
```

The operator pod also needs a Multus interface to reach remote APIs. Set `multus.network`
in the operator Helm values:

```bash
helm upgrade --install slaptain charts/operator \
  --set multus.network=infra/replication-net
```

#### 4. Install operator + SlapdCluster on both sites

```bash
# siteA
KUBECONFIG=~/.kube/config-siteA make operator-helm-install
KUBECONFIG=~/.kube/config-siteA make cluster-helm-install

# siteB (with its own externalPeers pointing at siteA — pass extra `-f` to helm directly)
KUBECONFIG=~/.kube/config-siteB make operator-helm-install
KUBECONFIG=~/.kube/config-siteB helm upgrade --install slapd ./charts/slapd \
    --namespace slaptain-testing --create-namespace \
    -f tests/values.slapd-persistent.yaml \
    -f tests/values.slapd-site-b.yaml
```

#### 5. Apply test resources on siteA only

```bash
KUBECONFIG=~/.kube/config-siteA make testing-apply
```

This creates the `default` SlapdDatabase, schemas, and the `slapd-test-passwords` Secret on
siteA. The data replicates to siteB automatically via cross-cluster syncrepl.

#### 6. Wait for replication convergence

Before running the tests, verify that data has replicated from siteA to siteB:

```bash
# Check siteA
ldapsearch -x -H ldap://localhost:13891 -D "cn=admin,dc=chuck-chuck-chuck,dc=net" \
  -w <ADMIN_PW> -b "dc=chuck-chuck-chuck,dc=net" -LLL "(ou=People)"

# Check siteB (use the routable address)
ldapsearch -x -H ldap://10.0.1.50:30389 -D "cn=admin,dc=chuck-chuck-chuck,dc=net" \
  -w <ADMIN_PW> -b "dc=chuck-chuck-chuck,dc=net" -LLL "(ou=People)"
```

Both should return `ou=People`.

### Running the tests

```bash
export E2E_REMOTE_LDAP_ADDR="10.0.1.50:30389"   # siteB address reachable from workstation
export E2E_REMOTE_ADMIN_PW="<ADMIN_PW>"           # siteB admin password (or omit if same as siteA)

make e2e-external-replication
```

This sets `E2E_EXTERNAL_REPL=1` and runs only the `external-replication` labeled tests.

| Env var | Required | Default | Description |
|---|---|---|---|
| `E2E_EXTERNAL_REPL` | set by Makefile | *(unset)* | Enables external replication tests |
| `E2E_REMOTE_LDAP_ADDR` | **yes** | — | `host:port` of siteB's LDAP, reachable from test runner |
| `E2E_REMOTE_ADMIN_PW` | no | siteA's admin password | Plaintext admin password for siteB |
| `NAMESPACE_TESTING` | no | `slaptain-testing` | siteA namespace |

If `E2E_REMOTE_ADMIN_PW` is not set, the test falls back to using siteA's admin password
(read from `slapd-passwords` in the local cluster). This works when both sites share the
same `credentialsSecretName`.

### What the tests verify

| # | Test | What it checks |
|---|---|---|
| 1 | Syncrepl stanzas present | Every RW pod on siteA has `rid=101` in `olcSyncRepl` |
| 2 | siteA → siteB | Write on siteA appears on siteB within 60 s |
| 3 | siteB → siteA | Write on siteB appears on siteA within 60 s |
| 4 | Peer removal | *(skipped — requires live CR modification)* |
| 5 | Status reporting | *(skipped — requires typed CRD client)* |
| 6 | Every database, A → B and B → A | Per-database marker writes replicate both ways for **each** replicated database (db1 stays in the iteration as the positive control; skips when `DB2_CR_NAME` is unset) |
| 7 | Per-database replication identity | `cn=repl-<db>,cn=slaptain-auth` binds on the **remote** site with the shared per-database password — catches unshared Secrets (err=49), which marker propagation alone cannot see |

### Troubleshooting

**Syncrepl stanzas not appearing:** Check the operator logs on siteA. The `reconcileReplication`
step connects to each pod via headless DNS. If the external peer's `bindPasswordSecretName`
Secret is missing or empty, the operator logs a warning and skips that peer.

```bash
kubectl logs -n slaptain-system deploy/slaptain | grep -i replication
```

**Data not replicating:** Verify syncrepl status from inside a pod:

```bash
kubectl exec -n slaptain-testing slapd-0 -c slapd -- \
  ldapsearch -H ldapi://%2frun%2fopenldap%2fslapd.ldapi \
  -Y EXTERNAL -b "olcDatabase={2}mdb,cn=config" olcSyncRepl olcMirrorMode 2>/dev/null
```

Check that the external peer URI is reachable from the pod (not just from your workstation):

```bash
kubectl exec -n slaptain-testing slapd-0 -c slapd -- \
  ldapsearch -x -H ldaps://10.0.1.50:30636 -b "" -s base 2>&1 || echo "unreachable"
```

Note: the distroless slapd image has no shell. Use the toolkit pod for more advanced debugging.

---

## Automated multi-site testing

The `e2e.sh` script automates the entire cross-cluster workflow: it deploys the
operator, SlapdClusters with mutual `externalPeers`, test resources, and runs the full e2e
suite (including external replication tests) — all from a single command.

With a lab config file in place (see "Node access" above), the whole thing
collapses to `./tests/e2e.sh test` — contexts, node-access IPs, registry and
network mode all come from `lab.yaml`, and only per-run knobs (`GIT_TAG`,
gates, `SLAPD_TAG_SUFFIX`) ride the command line.

### Prerequisites

- N Kubernetes clusters (minimum 2) reachable via kubectl contexts
- Container images pushed to a registry accessible from all clusters
- Helm 3 and Go installed on the workstation

### Quick start

**NodePort mode** (no Multus — uses NodePort services for cross-cluster replication):

```bash
make e2e-multisite CONTEXTS="s1 s2"
```

**Multus dynamic discovery** (default when `MULTUS_NETWORK` is set — recommended):

```bash
MULTUS_NETWORK=infra/replication-net make e2e-multisite CONTEXTS="s1 s2"
```

The operator queries each remote cluster's k8s API over the replication network to discover
pod Multus IPs automatically. No IPs need to be known in advance. The script provisions
cross-site RBAC and kubeconfig Secrets via `scripts/mesh-authorize-peers.sh`, then
configures `ExternalPeer.Discovery` on the SlapdCluster CRs.

**Multus static podAddresses** — removed from the harness (MESH-PLAN Phase 7).
The mode injected IPs read from pod annotations into `externalPeers[].podAddresses`,
which a `SlapdMesh` has no way to express, so it went with the hand-wired path.
The operator still accepts static `podAddresses` on a mesh-less `SlapdCluster`;
nothing in the suite exercises it. Use it by hand if the operator pod has no
Multus interface, or the remote k8s API is unreachable over the replication
network.

**Step-by-step:**

```bash
make e2e-multisite-setup    CONTEXTS="s1 s2"
make e2e-multisite-test     CONTEXTS="s1 s2"
make e2e-multisite-teardown CONTEXTS="s1 s2"
```

### What setup does

```
┌──────────────────────┐   ┌──────────────────────┐   ┌──────────────────────┐
│ s1 (context[0])      │   │ s2 (context[1])      │   │ s3 (context[2])      │
│                      │   │                      │   │                      │
│ operator (+ Multus)  │   │ operator (+ Multus)  │   │ operator (+ Multus)  │
│ SlapdCluster "slapd" │◄─►│ SlapdCluster "slapd" │◄─►│ SlapdCluster "slapd" │
│   replicas: 3        │   │   replicas: 3        │   │   replicas: 3        │
│   externalPeers:     │   │   externalPeers:     │   │   externalPeers:     │
│     site-s2, site-s3 │   │     site-s1, site-s3 │   │     site-s1, site-s2 │
│                      │   │                      │   │                      │
│ test resources       │   │ (data replicates in) │   │ (data replicates in) │
│ slapd-external (NP)  │   │ slapd-external (NP)  │   │ slapd-external (NP)  │
└──────────────────────┘   └──────────────────────┘   └──────────────────────┘
        ▲                           ▲
        │       test runner         │
        └───── (workstation) ───────┘
```

1. Discovers each cluster's node IP
2. Generates random shared credentials (admin, root, replication passwords)
3. Per cluster: creates namespace, credentials Secret, TLS cert (with node IP SAN), operator
   (with Multus annotation in dynamic discovery mode)
4. Extracts each cluster's CA, creates cross-trust Secrets on every other cluster
5. **(Dynamic discovery only)** Runs `scripts/mesh-authorize-peers.sh` to create RBAC and
   kubeconfig Secrets for cross-site API access over the replication network
6. Deploys SlapdCluster on each cluster **without** externalPeers (Multus) or **with**
   NodePort-based externalPeers (no Multus)
7. Waits for StatefulSets and SlapdCluster to reach Running
8. Configures externalPeers:
   - **Dynamic**: Helm upgrade with `discovery.kubeconfigSecret` references
   - **Static**: Discovers Multus IPs from pod annotations, Helm upgrade with `podAddresses`
   - **NodePort**: Already configured in step 6
9. Creates `slapd-external` NodePort services (always — needed for test runner access)
10. Applies test resources, waits for convergence

### Configuration

| Env var | Default | Description |
|---|---|---|
| `CONTEXTS` | *(required)* | Space-separated kubectl context names |
| `NAMESPACE` | `slaptain-system` | Operator namespace |
| `NAMESPACE_TESTING` | `slaptain-testing` | Testing namespace |
| `NODEPORT_LDAP` | `30389` | NodePort for plain LDAP (test runner access) |
| `NODEPORT_LDAPS` | `30636` | NodePort for LDAPS (test-runner access; cross-site peers no longer use it) |
| `MULTUS_NETWORK` | *(unset)* | NAD reference (e.g. `infra/replication-net`). Enables Multus mode |

---

## ITS#9398 storm reproduction (`tests/e2e-storm-repro.sh`)

The no-storm assertion in `dataloss_recovery_test.go` guards against the
ITS#9398 stale-cookie refresh storm — **not** ITS#9580, which this file called
it until 2026-10-23 and which is a different bug. ITS#9398 is fixed in no
release of either version line; since 0.5.0 the accesslog
`syncprov-checkpoint` default addresses its precondition on both. A healthy
e2e mesh never develops the conditions that trigger it on its own. `tests/e2e-storm-repro.sh`
manufactures them deliberately, on a multi-site OpenLDAP 2.6 (`-ol26`) mesh:

- **dormancy** — one write through an otherwise idle site (the last context),
  so a serverID stamps a CSN into every cookie and then goes silent;
- **ammunition** — the `storm-repro` fixture's 5-minute `accesslogPurge` ages
  that CSN out of every journal (re-armed and re-aged before every iteration);
- **trigger** — the dataloss spec's PVC-loss recovery, run under live write
  churn on two sites, iterated until the no-storm assertion goes red or
  `MAX_ITERS` is reached.

```bash
GIT_TAG=<pushed-tag> ./tests/e2e-storm-repro.sh              # sites from lab.yaml
GIT_TAG=<tag> MAX_ITERS=5 SKIP_SETUP=1 ./tests/e2e-storm-repro.sh <ctx...>
```

Exit codes: `0` = red observed (record the evidence in ADR-021), `3` = honest
negative after `MAX_ITERS`, `2` = the suite failed on something other than the
storm spec. Requires ≥2 sites, both image pairs pushed at `GIT_TAG`, `yq` v4
and local `ldap-utils`.

**Measured so far (2026-09-11, six armed triggers):** engineered dormancy
reliably produces *isolated* staleness (exactly 3 `sync cookie is stale`
answers, twice) that self-heals in one refresh round — once the dormant SID's
entries purge out entirely, the journals' minCSN tracking stops naming it. The
persistent cascade additionally needs the refresh to regress a `contextCSN` on
the refreshed node (the replay-order race described in upstream commit
`414866b8`'s own FIXME), which no trigger hit. Raising the odds means
provoking that regression (larger DIT, heavier mid-refresh write pressure),
not more dormancy. Full record: ADR-021.

---

## Migration scenario tests (consumer-only ↔ peer, ADR-010 3f)

Exercises the hot-migration mode transitions in a single Kubernetes cluster by
standing up two SlapdClusters in separate namespaces:

| Cluster | Namespace | Role |
|---|---|---|
| `fakeprod` | `fakeprod` | Peer-mode slaptain with `deltaSync: false` — mimics a legacy non-slaptain provider that speaks plain syncrepl |
| `slaptain` | `slaptain-target` | Starts in `mode: consumer-only` with an externalPeer pointing at `fakeprod` via in-cluster DNS |

```bash
make e2e-migration                # full setup + test + teardown
# or step-by-step:
make e2e-migration-setup
make e2e-migration-test
make e2e-migration-teardown
```

The Ginkgo spec (`tests/e2e/migration_test.go`, labeled `migration`) opens
LDAP connections to **both** clusters (each via its own NodePort) and asserts:

1. The seeded entry from `fakeprod` reaches `slaptain` via plain syncrepl.
2. Operational attributes (`entryUUID`, `creatorsName`, `createTimestamp`)
   on slaptain's copy match fakeprod's byte-for-byte — direct source-vs-target
   comparison, not relying on protocol-correctness reasoning.
3. Writes to `slaptain` in consumer-only mode are rejected with
   `unwillingToPerform` (slapd's response when `olcReadOnly: TRUE`).
4. Patching `spec.replication.mode: peer` triggers in-place promotion —
   `status.replicationMode` converges to `peer` without recreating the pod
   (asserted via pod UID + slapd container `StartedAt` comparison).
5. Writes succeed post-promotion.
6. `entryUUID` on slaptain is unchanged across the promotion (different
   invariant from #2: proves no re-sync happened — metadata-only transition).

### Configuration env vars

| Env var | Default | Purpose |
|---|---|---|
| `NAMESPACE_OPERATOR` | `slaptain-system` | Operator namespace |
| `NAMESPACE_FAKEPROD` | `fakeprod` | Source-cluster namespace |
| `NAMESPACE_SLAPTAIN` | `slaptain-target` | Target-cluster namespace |
| `NODEPORT_SLAPTAIN` | `30389` | NodePort for slaptain LDAP access from the test runner |
| `NODEPORT_FAKEPROD` | `30390` | NodePort for fakeprod LDAP access (source-vs-target comparison) |
| `SUFFIX` | `dc=example,dc=org` | Shared base DN |
| `SHARED_REPL_PW` | random | Plaintext replication-bind password (must match across both clusters) |

---

## Debugging with the toolkit

The slapd image is distroless and has no shell. For interactive LDAP debugging there are two
options, both based on the `slapd-toolkit` image (ldap-utils, python3, ldap3, pyyaml).

### Option A — persistent toolkit pod (`charts/slapd-toolkit`)

A long-running Deployment pre-wired to operator-managed Secrets and the cluster CA:

```bash
make toolkit-install
kubectl rollout status deployment/toolkit -n slaptain-testing

kubectl exec -it -n slaptain-testing deploy/toolkit -- bash
```

Defaults assume `clusterName: slapd` and `dbName: default` (matches `tests/resources/example/`).
Override via `--set clusterName=... --set dbName=...` if your CRs are named differently.

Pre-set inside the pod:

| Variable | Source |
|---|---|
| `$SLAPD_HOST` | `clusterName` value (resolves to in-cluster service `slapd`) |
| `$LDAP_ADMIN_PW` | `<dbName>-credentials` / `root-password` (data admin) |
| `$LDAP_ROOT_PW` | `<clusterName>-config-password` / `root-password` (cn=config admin) |
| `$LDAPTLS_CACERT` | `/etc/ldap/tls/ca.crt` (mounted from `slapd-tls` Secret) |

### Option B — `tests/pod-debug.sh` (ephemeral debug container)

Wraps `kubectl debug` against a running slapd pod, attaching the toolkit image and a custom
profile (`tests/debug-profile.json`) that grants `SYS_PTRACE`, `SYS_ADMIN`, `NET_ADMIN`, and
`NET_RAW` for low-level diagnostics.

```bash
# Interactive shell with admin/root passwords pre-loaded as env vars
./tests/pod-debug.sh -i slapd-0

# Collect mode: dumps diagnostic artifacts under pod-debug-<pod>-<timestamp>/
./tests/pod-debug.sh slapd-0
```

Use `-n <namespace>` to target a non-default test namespace.

### Option C — raw `kubectl debug`

Bare equivalent of Option B without the helper script:

```bash
kubectl debug -n slaptain-testing slapd-0 \
  --image=ghcr.io/chuck-chuck-chuck-net/slaptain/slapd-toolkit:latest \
  --target=slapd -it -- bash
```

You then need to fetch credentials yourself, e.g.:

```bash
LDAP_ADMIN_PW=$(kubectl get secret -n slaptain-testing default-credentials \
  -o jsonpath='{.data.root-password}' | base64 -d)
```

### Useful commands

```bash
# Verify connectivity (anonymous, LDAPS)
ldapsearch -x -H ldaps://$SLAPD_HOST -LLL -s base

# Inspect config DB: find database entries with their suffix and rootDN
ldapsearch -x -H ldaps://$SLAPD_HOST -D "cn=admin,cn=config" -w "$LDAP_ROOT_PW" \
  -b "cn=config" -LLL -s sub "(olcSuffix=*)" olcSuffix olcRootDN

# Discover the data baseDN from rootDSE (anonymous)
ldapsearch -x -H ldaps://$SLAPD_HOST -b "" -s base namingContexts

# Verify a readpw ACL — replace <baseDN>, <user>, <password>
ldapsearch -x -H ldaps://$SLAPD_HOST \
  -D "uid=<user>,ou=Readpw,<baseDN>" -w "<password>" \
  -b "ou=Mail,<baseDN>" -LLL -s sub "(objectClass=*)" userPassword
```

### Reading slapd logs

slapd logs use hex epoch timestamps (`69aafab1.06e09e7d`). To convert them to ISO 8601:

```bash
kubectl logs -n slaptain-testing slapd-0 | ./tests/decode-slapd-ts.sh
```
