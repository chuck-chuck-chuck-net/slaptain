# slctl — SlapdCluster CLI

`slctl` is a diagnostic and verification tool for SlapdCluster resources managed by the slaptain
operator. It queries the Kubernetes API and live LDAP instances to show cluster state, run
consistency checks, and collect debug artifacts.

## Build

```bash
make build-slctl    # → bin/slctl
```

## Global Flags

| Flag | Short | Description |
|---|---|---|
| `--namespace` | `-n` | Target namespace (default: kubeconfig context) |
| `--all-namespaces` | `-A` | List across all namespaces |
| `--kubeconfig` | | Path to kubeconfig |
| `--json` | | Machine-readable JSON output |

Tab completion for SlapdCluster names and namespaces works out of the box:
```bash
source <(slctl completion zsh)    # or bash/fish/powershell
```

---

## Commands

### `slctl status [name]`

Shows CR-level status: phase, replica counts, conditions, replication, external peers.

```
$ slctl status -n slaptain-testing slapd
SlapdCluster: slaptain-testing/slapd
────────────────────────────────────────
  Phase:              Running
  Replicas:           3/3 ready
  Read-Only:          1/1 ready
  Replication:        true
  ...
```

This reads only the SlapdCluster resource — no pod connections or LDAP queries. Use this for
a quick overview; use `inspect` for the full picture.

---

### `slctl inspect [name]`

The main diagnostic command. Port-forwards to each pod, queries its LDAP instance, then runs
automated consistency checks against the gathered data.

```
$ slctl inspect -n slaptain-testing slapd
SlapdCluster: slaptain-testing/slapd
Formation:    formed 2026-04-16T14:30:12Z
────────────────────────────────────────

  Pod: slapd-0  [Running, ready]
    namingContexts: cn=accesslog-default, dc=chuck-chuck-chuck,dc=net
    contextCSN (dc=chuck-chuck-chuck,dc=net):
      20260416143539.536592Z#000000#000#000000
    syncRepl:
      {0}rid=002 provider=ldaps://slapd-1.slapd-headless...
      {1}rid=003 provider=ldaps://slapd-2.slapd-headless...
    multiProvider: TRUE

  ...

Checks:
  [OK  ] rw-replica-count           3/3 ready
  [OK  ] ro-replica-count           1/1 ready
  [OK  ] pod-readiness              all pods running and ready
  [OK  ] naming-contexts            RW: data + 1 accesslog(s), RO: data only
  [OK  ] accesslog-consistency      2 database/pod pair(s): logbase = olcAccessLogDB = log olcSuffix
  [OK  ] csn-convergence            2 database(s): all 4 pods report identical contextCSN for each
  [OK  ] syncrepl-stanza-count      RW: 2 each, RO: 3 each
  [OK  ] syncrepl-skip-self         no RW pod replicates from itself
  [OK  ] multi-provider             TRUE on RW, absent on RO
  [OK  ] rid-uniqueness             all RIDs unique within each pod

10 passed, 0 warnings, 0 failed
```

Exits non-zero if any check fails.

#### `--short` flag

Suppresses per-pod detail, shows only the checks summary. Designed for CI pipelines:

```bash
slctl inspect --short -n slaptain slapd || echo "UNHEALTHY"
```

#### Per-Pod Fields

| Field | Source | What it tells you |
|---|---|---|
| **namingContexts** | rootDSE (anonymous) | Which databases the pod serves. RW pods should have the data suffix plus one `cn=accesslog-<database>` per replicated database (ADR-019). RO pods should have only the data suffix. |
| **contextCSN** | Each data suffix's base entry (anonymous) | The replication state vector, one section per database — see [Understanding contextCSN](#understanding-contextcsn). `none readable` means the pod serves that database but the probe got nothing back. |
| **syncRepl** | cn=config (config admin) | The `olcSyncRepl` stanzas — which peers this pod replicates from. |
| **multiProvider** | cn=config (config admin) | `TRUE` on RW pods (N-way multi-master). Absent on RO pods. |

The cn=config queries require the config admin password from the `<name>-config-password` Secret.
If the Secret is not readable (RBAC), those fields are omitted with an error message and the
corresponding checks are skipped.

#### Formation

The `Formation:` line reports `status.formedAt`: `formed <time>` once the operator has seen
every desired read-write pod Ready at once, `not yet formed` before (ADR-061). It is
information, not a check, and never fails; `--json` carries it as `formedAt`, absent until the
cluster formed. A formed cluster with no Ready pod reports phase `Degraded`, not
`Bootstrapping`.

#### Check Reference

| Check | Pass | Fail | Warn |
|---|---|---|---|
| **rw-replica-count** | `status.readyReplicas == spec.replicas` | Mismatch | — |
| **ro-replica-count** | `status.readOnlyReadyReplicas == spec.readReplicas` | Mismatch | — |
| **pod-readiness** | All pods Running + Ready condition True | Lists not-ready pods | — |
| **naming-contexts** | RW: one `cn=accesslog-<database>` per replicated database + data suffix. RO: data suffix only. | Missing or unexpected DB | Legacy shared `cn=accesslog` still present (mid-migration), or an orphan log with no `SlapdDatabase` |
| **accesslog-consistency** | Per replicated DB: `logbase` = `olcAccessLogDB` = log `olcSuffix`; no two DBs share a log | Local disagreement, missing overlay, absent log DB, or two DBs sharing one log (ADR-019) | Legacy shared `cn=accesslog` still in use by a single DB. External-peer `logbase` is reported as information — it is evaluated on the peer (ADR-019 R9) and never fails |
| **csn-convergence** | Per database: all pods report identical contextCSN vectors for that suffix | A database readable on some pods and not on others | Divergence on a database (groups + lag), or a database with no contextCSN anywhere |
| **syncrepl-stanza-count** | RW: `(replicas-1) + externalPeers` stanzas. RO: `replicas` stanzas. On a `meshRef` cluster the external half is **derived** from the `SlapdMesh`, not read from the spec — see *Mesh-derived peers* below. | Mismatch | — |
| **mesh-resolution** | `spec.meshRef` is set and the operator reports `MeshResolved=True` | Operator reports `False`/`Unknown`, or has published no verdict at all — in both cases the derived peer set cannot be trusted | — |
| **external-peers** | Every peer the operator resolved is accounted for | A resolved peer is missing | — |
| **syncrepl-skip-self** | No RW pod has a syncrepl stanza pointing to itself | Self-replication detected | — |
| **multi-provider** | `TRUE` on all RW pods; absent/FALSE on RO pods | Wrong value | — |
| **rid-uniqueness** | All RIDs unique within each pod | Duplicate RIDs | — |
| **external-peers** | All external peers report `connected` in status | Lists disconnected peers | — |

Replication checks are skipped when `spec.replication.enabled` is false.

---

### `slctl debug-dump <name>`

Collects artifacts into a timestamped directory:

- CR YAML + status JSON
- Per-pod: pod YAML, container logs (current, previous, init), rootDSE, contextCSN, syncrepl config, ACLs
- Services, StatefulSets, PVCs
- Secret names and keys (never content)
- Cluster events
- Operator pod logs (filtered to this cluster)

```
$ slctl debug-dump -n slaptain-testing slapd
Collecting debug artifacts in slctl-debug-slapd-20260416-163000/
  slapdcluster.yaml
  status.json
  pod-slapd-0.yaml
  logs-slapd-0.txt
  ...
Done. 28 artifacts collected
```

---

## Mesh-derived peers (ADR-028)

A `SlapdCluster` with `spec.meshRef` does **not** carry its external peers in
`spec.replication.externalPeers`. The operator derives them from the `SlapdMesh`
plus its own site identity and applies the result in memory only — deliberately,
so that every site's `SlapdCluster` object stays byte-identical (ADR-028 §3).

So `slctl` cannot read the peer set off the spec, and it does not re-derive it
either. Re-deriving would make `slctl` a second authority on a derivation whose
output is baked into replicated data, free to disagree with the operator you are
using it to debug — and it would not even be sufficient, since a peer's
*discovered addresses* come from the operator's live queries to remote API
servers. Instead `slctl` reads back what the operator published in
`status.externalPeerStatuses`, and reports the `MeshResolved` condition as the
provenance of that reading.

Consequences when using `status` or `inspect` on a mesh cluster:

- A `Mesh:` header names the referenced `SlapdMesh` and states that the peers
  below were read from status as of the operator's last status write. Freshness
  is therefore bounded by the operator, not by `slctl`.
- If the operator reports `MeshResolved=False`/`Unknown`, or has published no
  verdict, the peers shown are labelled `LAST KNOWN` (or explicitly
  `UNKNOWN, not empty` when status carries none) and `inspect` **fails** the
  `mesh-resolution` check. An empty peer list is never printed as though it
  meant "this cluster has no peers".
- `--json` carries `meshRef`, `externalPeerSource` (`spec` | `mesh` | `unknown`)
  and `meshNote`. A non-mesh cluster reports `externalPeerSource: "spec"` and is
  otherwise byte-identical to previous releases.

## Understanding contextCSN

The **contextCSN** (Context Change Sequence Number) is how OpenLDAP tracks replication state.
It's a vector clock: one CSN per server that has ever originated a write.

Format: `YYYYMMDDHHMMSS.µs#count#serverID#modcount`

Example from a 3-node cluster:
```
20260416143539.536592Z#000000#000#000000
```

### What "in sync" means

**All pods report identical contextCSN vectors.** Every pod has received and applied every write
from every originator. This is the steady state for an idle or lightly loaded cluster.

### What divergence means

A `contextCSN` vector belongs to **one database on one pod** (ADR-008 amendment
2026-09-14), so the check compares each suffix only against itself and reports a
verdict per database — the cluster verdict is the worst of them, and every
non-passing segment names its suffix. Two databases are never compared to each
other: their vectors differ by construction, and the "lag" such a comparison
produces is the age gap between two unrelated write histories.

If a database's pods report different CSNs, replication is lagging on that
database. `inspect` groups the pods by CSN vector and warns:

```
[WARN] csn-convergence  dc=example,dc=org: 2 distinct CSN vectors (slapd-1 behind slapd-0 by 39.5s): [slapd-0,slapd-2] vs [slapd-1]
```

A database that is readable on some pods but not on others **fails** the check
(exit code non-zero) and names the silent pods. The cause is not knowable from
here: an initial sync that never completed, a hidden glue suffix entry, which
takes `contextCSN` with it (ADR-025), or an ACL denying this probe's anonymous
read — `suffix-visibility` discriminates the second.

This means slapd-1 hasn't received the latest write yet. In practice:
- **Transient divergence** (seconds): Normal during active writes. Recheck after a pause.
- **Persistent divergence** (minutes+): Indicates a replication problem — network partition,
  TLS certificate issue, or a pod that can't reach its peers.

### CSN and read-only replicas

RO pods consume from all RW masters. They should converge to the same CSN as the RW cluster,
possibly with a brief lag after writes. Persistent RO divergence usually means the RO pod can't
reach one or more RW masters.

---

## Interpreting syncRepl Stanzas

Each `olcSyncRepl` entry tells this pod "pull changes from that peer." The key fields:

| Field | Meaning |
|---|---|
| `rid=NNN` | Replication ID — unique within this pod. In-cluster: 001–099. External: 101+. |
| `provider=ldaps://...` | The peer URI this pod replicates from. |
| `type=refreshAndPersist` | Long-lived connection; changes pushed as they happen. |
| `searchbase=...` | What subtree to replicate (the data suffix). |

### Expected topology

For a cluster with **N RW replicas** and **M external peers**:

| Pod type | Stanza count | Targets |
|---|---|---|
| Each RW pod | `N - 1 + M` | All other RW pods (skip self) + all external peers |
| Each RO pod | `N` | All RW pods (no external peers) |

### What to look for manually

- **Missing stanza**: A pod that should replicate from peer X but doesn't — that pod won't
  receive writes originating at X (or forwarded through X).
- **Self-replication**: A RW pod with a stanza pointing to itself — configuration error,
  wastes resources.
- **Duplicate RID**: Two stanzas with the same `rid=` on one pod — undefined behavior in
  OpenLDAP (one stanza silently ignored).

All of these are caught automatically by the checks.

---

## Example Workflows

### Post-deployment validation
```bash
slctl inspect --short -n slaptain slapd
# Exit code 0 = all checks pass; non-zero = failures found
```

### Investigating replication lag
```bash
slctl inspect -n slaptain slapd --json | jq '.[].pods[] | {name, contextCSNBySuffix}'
```

### Collecting a support bundle
```bash
slctl debug-dump -n slaptain slapd
tar czf ldap-debug.tar.gz slctl-debug-slapd-*/
```

## The default way to reach a cluster

`bin/slctl` (also installed to `/usr/local/bin/slctl`) is a diagnostic and management tool
for SlapdCluster resources. Source: `operator/cmd/slctl/`.

**It is the default way to reach a cluster, not merely an option.** Reaching slapd by hand
means a `kubectl port-forward`, a `kubectl get secret … | base64 -d`, a bind DN assembled
from the right resource, and a background process to kill afterwards — four chances to get it
wrong, repeated in every script and runbook that does it. `slctl` discovers all of that from
the CRs. So: **do not hand-roll port-forward + ldapsearch plumbing** in docs, runbooks,
scripts or ad-hoc debugging. Reach for `slctl ldapsearch` / `ldapadd` / `ldapmodify` /
`ldapdelete`, `slctl inspect`, `slctl aws`, `slctl debug`. `--verbose` prints the equivalent
raw commands (password masked) when you need to show the mechanism or hand someone a
one-liner that does not need slctl.

Two traps worth knowing before you conclude it does not work:

- **A stale binary reads as a broken cluster.** `/usr/local/bin/slctl` is whatever was
  installed last, and against newer CRDs it fails with an unmarshal error that looks like
  cluster damage. `make build-slctl` (or `make install-slctl`) first when working on a branch
  that changed the API.
- **`--as` selects the identity, and the default is the DATA admin.** Anything under
  `cn=config`, and any accesslog DB, needs `--as config`; the data rootDN is genuinely denied
  there (ADR-020). That is a different database with a different rootDN, not a failure.

The e2e suite is the deliberate exception: it talks to pods directly because it is testing the
endpoints themselves.

## Command reference

| Command | Purpose |
|---|---|
| `slctl status [-n ns] [name]` | Quick overview: phase, replicas, replication, conditions |
| `slctl inspect [-n ns] [name]` | Per-pod LDAP queries + automated consistency checks (CSN convergence, topology, stanza counts). Per-database quantities are gathered and judged **per data suffix** — `contextCSN` is probed for every non-`cn=` naming context and the `csn-convergence` verdict is the worst over databases, naming the one it indicts (ADR-008 amendment 2026-09-14), alongside the ADR-025 suffix probes. `--short` for CI (checks only — every database's verdict still shows). `--json` carries `pods[].contextCSNBySuffix`, `pods[].syncReplBySuffix` and `pods[].multiProviderBySuffix`. Since 2026-09-28 the same per-suffix rule covers the syncrepl side: `syncrepl-stanza-count`, `syncrepl-skip-self`, `multi-provider`, `external-syncrepl` and `rid-uniqueness` judge **every replicated database** (scoped by the CRs' `replication.enabled`, so a non-replicated database is not held to a stanza count), and the per-pod display labels each stanza set with its suffix. `rid-uniqueness` is now cross-database, which is the collision it exists for (ADR-031 per-DB `ridSegment`). `accesslog-mincsn` (2026-10-11) is the ITS#9398 storm detector: on every RW pod's accesslog DBs, read as the config admin, every `minCSN` sid must appear in `contextCSN` — a missing one means that pod refuses every consumer of the log with `sync cookie is stale`, while `csn-convergence` stays green (docs/ITS-9398-STORM-SIGNATURE.md); `tests/e2e.sh` runs it on every site after the suite. Exits non-zero on check failure |
| `slctl rid decode <rid>` | Read a syncrepl RID back as the coordinate ADR-031 made it: `rid = 1 + segment·M + offset`, `M = podsPerSite + maxSites`. **Works with no cluster** — the default layout (`8x12`) is compiled in, so the offline path is the base case and not a degraded one; `--offline` pins it, `--layout <P>x<S>` decodes against another mesh's shape. **Does better with one**: the segment resolves to the SlapdDatabase declaring that `ridSegment`, the peer site index to the site declaring that `serverIDIndex` (ADR-028), and the layout comes from the `SlapdMesh` actually in force. `--cluster` only needed when the namespace holds more than one. **It has no failure channel — it has five answers**, each a different next step for the reader (ADR-031 Consequences): a coordinate; `reserved` (rid 0, never allocated — look for an unassigned stanza); `outside-matrix` (inside slapd's 0..999 band, above this layout's `C·M` — most likely a stanza written before the ADR-031 renumber, and the one case this command exists for); `outside-band` (not a replica ID at all); `layout-unusable` (the fault is the layout, not the number). Anything unresolved is said in words — "no SlapdDatabase of cluster … declares ridSegment 15" — never left as silence, which would read identically to "resolved to nothing"; a layout that could not be read is decoded against the defaults and **labelled untrusted** rather than silently assumed. A local offset names the pod at that ordinal **of the site the stanza came from**, which is not necessarily the cluster you pointed at. `--json` carries the layout's derived `segmentWidth`/`maxSegments` so a consumer need not re-implement the formula |
| `slctl debug-dump [-n ns] <name>` | Collect CR YAML, pod logs, LDAP state (rootDSE, contextCSN, syncrepl, ACLs), services, PVCs, events, operator logs into a timestamped directory |
| `slctl debug [cluster] [--pod <ord>] [-- cmd...]` | Attach an ephemeral **slapd-toolkit** debug container to a slapd pod (`kubectl debug --target=slapd`, defaults to `bash`; slapd is PID 1 there, its LDAP on `localhost:1024`). **Auto-detects the namespace's PodSecurity level** via a server-side dry-run probe and adapts: **privileged** → root + `SYS_PTRACE`/`SYS_ADMIN`/`NET_ADMIN`/`NET_RAW`, slapd's *live* FS at `/proc/1/root/`, `strace -p 1` works; **baseline** → root, no added caps, slapd PVCs mounted **read-only** at `/config`/`/data`/`/accesslog` (warns, prints the label command to unlock full power); **restricted** → UID 1024 + the same read-only mounts. `--no-privileged` forces the mount mode. Toolkit image auto-derived from the target pod's *running* slapd image (not the CR spec, so it works when `spec.images` is operator-defaulted; `--image` to override). The slapd container's own hardened security context is never touched. NB: `kubectl debug` ephemeral containers persist on the pod until it is recreated |
| `slctl aws --from <kind>/<name> [aws-args...]` | Wraps the system `aws` CLI the way `ldapsearch` is wrapped: the bucket's endpoint and credentials come from a slaptain resource, everything else passes through verbatim. **The source is always named** — `sb`/`ssb`/`sd`/`sr` (`spec.storage`, `spec.storage`, `spec.bootstrapFrom.s3.storage`, `spec.source.s3.storage`). Four kinds carry an `S3StorageSpec` and they routinely disagree, so there is no well-defined "the obvious one"; slctl discovers connection details, it does not guess intent — the deliberate asymmetry with `ldapsearch`, where a namespace's one SlapdCluster IS a fact to discover. Credentials (`access-key-id`/`secret-access-key`) go into the child's ENVIRONMENT, never argv, and an inherited `AWS_ENDPOINT_URL`/`AWS_SESSION_TOKEN`/`AWS_REGION` never outranks the resolved one. **Endpoint:** a cluster-internal Service DNS name (`<svc>.<ns>.svc[.<domain>]`, or a single label) is port-forwarded and rewritten to `localhost` — that is the whole point, since the endpoint is written for the pods, not for your laptop; anything else is used as-is and an empty one means real AWS. `<svc>.<ns>` is NOT treated as in-cluster (indistinguishable from `s3.example`). A scheme is required: guessing http vs https wrong sends a credential in clear. `insecureTLS` prepends `--no-verify-ssl`; an https endpoint reached THROUGH a forward warns rather than silently disabling verification. `--verbose` prints the port-forward and the full invocation with the secret access key masked (`--show-password` to show it) |
| `slctl ldapsearch [slctl-flags] [ldapsearch-args...]` | Wraps system `ldapsearch` with auto-discovered `-H`/`-D`/`-w`. Endpoint preference: LoadBalancer → NodePort → direct pod IP → port-forward. `--as admin\|config\|replication\|<DN>` selects the bind identity (default `admin`); `--anonymous` skips the bind. `--pod <ord>` targets one pod (RW or RO) — direct pod IP when reachable, else a port-forward. `--ldaps` for TLS; `--as config` (or the literal `cn=admin,cn=config`) takes `ldaps` without it when the cluster has `spec.ldap.tls.enabled`, because slapd refuses that bind in plaintext there (ADR-058) — `inspect` and `debug` likewise negotiate StartTLS before their `cn=config` reads. Verification stays off (`LDAPTLS_REQCERT=never`). `--cluster`/`--database` only needed when the namespace has more than one. **Direct pod IPs (pod-routed labs / on-node shells):** whether the client can reach pod IPs directly is a property of the network path, so it is **autodetected, not configured**: a specific (non-default) kernel FIB route covering the pod IP — the artifact left by whoever set up native routing — gates one short confirming TCP dial; machines with only a default route pay nothing and port-forward as before. `--direct` forces it (skips the route check), `SLCTL_DIRECT_POD_IPS=always\|never\|auto` overrides detection (e.g. `never` in odd overlapping-CIDR setups, `always` behind a router that holds the pod-CIDR route). **Endpoint overrides (dual-homed/lab clusters where the auto-picked NodePort node IP is unreachable):** `--port-forward` forces a port-forward to pod-0 even when a NodePort/LB Service exists; `--node-ip <ip>` overrides the node address used for a NodePort endpoint (mirrors e2e `E2E_NODE_ACCESS_IP`). **Transparency:** `--verbose` prints the reproducible `kubectl port-forward` + `ldap*` command line so you can run it by hand ("disenchant the magic"), with the bind password **masked** as `<password>`. `--show-password` prints it in clear — named so that landing a credential on a terminal and in shell history is never a surprise. `--redact-password` (the old opt-in, from when clear text was the default) is still accepted, is now redundant, and still wins if combined with `--show-password`: contradictory flags resolve toward the answer that cannot leak. Reversed 2026-09-28 — the original "labs, not our job to patronize" call holds right up until the terminal is on a projector, and "remember the extra flag" is exactly what nobody remembers while presenting. **Reading an accesslog:** a log DB (`cn=accesslog-<database>`) grants read to the node-local `cn=repl-<database>,cn=slaptain-auth` and nothing else, with `cn=admin,cn=config` as its rootDN (ADR-020), so `--as config` and `--as replication` can read it while the default `--as admin` — the *data* rootDN — is **denied**; that is a different database with a different rootDN, not a bug. **A cluster with no database is still readable:** the SlapdDatabase lookup is conditional on the bind, not unconditional — only the identities a database *defines* (`admin`'s rootDN and credentials Secret, `replication`, the short-form literal DNs completed with its suffix) need one. `--as config` and `--anonymous` do not, so a freshly applied SlapdCluster — or one whose SlapdDatabase CRs have not landed yet — answers `cn=config` queries, which is exactly the window you want them in. Sibling commands: `ldapadd`, `ldapmodify`, `ldapdelete` (same flags, read LDIF from stdin or `-f`) |

Common flags: `--context`, `--kubeconfig`, `-n namespace`, `--json`, `-A` (all namespaces).

## Reading a pod's databases ON DISK (not what slapd serves)

`slctl debug` mounts the slapd PVCs read-only at `/config`, `/data` and
`/accesslog`, which makes it the way to inspect **on-disk** state — distinct
from what `ldapsearch` returns, which is whatever slapd holds in memory. The
two genuinely differ: a log DB's `contextCSN` is only written by a syncprov
checkpoint or a clean shutdown, so a healthy pod routinely serves values that
are not on disk at all (`docs/ITS-9398-REPRODUCTION.md`).

Four obstacles, in the order you will hit them:

1. **The toolkit image has no `slapcat`** — it ships `ldap-utils`, the *client*
   package. Use `--image` to swap in `slapd-init`, which carries the matching
   server toolchain and a shell:
   `--image <registry>/slaptain/slapd-init:<same tag as the pod's slapd>`.
2. **`slapcat -F /config/slapd.d` fails** with
   `olcDbDirectory: value #0: invalid path: Read-only file system` — the config
   load insists the database directory is writable. Do not fight it; copy the
   LMDB file out and use a throwaway config instead.
3. **`mdb` is a loadable module in this build**, so a hand-written config needs
   `moduleload back_mdb.la` or you get `Unrecognized database type (mdb)` —
   which looks exactly like "the attribute is absent" if you grep past it.
4. **Databases are one directory per CR name**: `/accesslog/<db>/data.mdb`,
   `/data/<db>/data.mdb`.

```bash
slctl debug slapd --context <ctx> -n slaptain-testing --pod 0   --image <registry>/slaptain/slapd-init:<tag> -- bash -c '
rm -rf /tmp/w; mkdir -p /tmp/w/db
cp -a /accesslog/<db>/data.mdb /tmp/w/db/
cat > /tmp/w/c.conf <<EOF
include /etc/ldap/schema/core.schema
include /etc/ldap/schema/cosine.schema
modulepath /usr/lib/ldap
moduleload back_mdb.la
moduleload accesslog.la
moduleload syncprov.la
database mdb
suffix "cn=accesslog-<db>"
directory /tmp/w/db
EOF
slapcat -f /tmp/w/c.conf -b "cn=accesslog-<db>" | awk "/^dn:/{n++} n<2"'
```

Two cautions. Always look at raw `slapcat` output before grepping — a config
error and a genuinely missing attribute are indistinguishable once filtered.
And each `slctl debug` call adds an **ephemeral container that persists until
the pod is recreated**, so batch your commands into one invocation.

Example after a failed e2e test:
```bash
slctl inspect -n slaptain-testing slapd
slctl debug-dump -n slaptain-testing slapd
```
