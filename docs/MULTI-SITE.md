# Multi-Site Deployments

How to run one LDAP directory across several Kubernetes clusters, and how to
tell whether it is healthy.

The design record is
[ADR-028](adrs/adr-028-mesh-scoped-vs-site-scoped.md); this is the user-facing
half. The chart reference is [`charts/slapd-mesh/README.md`](../charts/slapd-mesh/README.md).

---

## The model

A **mesh** is a set of **sites**. A site is one Kubernetes cluster carrying
slapd pods. The sites share no API server and no control plane — that is the
architecture, not a limitation to work around — and they exchange LDAP changes
directly with each other over delta-syncrepl.

Four layers, each referencing the one above:

```
SlapdMesh  ←── meshRef ──  SlapdCluster  ←── clusterRef ──  SlapdDatabase
                                          ←── clusterRef ──  SlapdSchema
```

| Layer | Describes | One per |
|---|---|---|
| `SlapdMesh` | the sites, the network between them, the trust | deployment (shared by every site) |
| `SlapdCluster` | the slapd StatefulSet at *this* site: replicas, storage, TLS | mesh, usually |
| `SlapdDatabase` | one data tree: suffix, ACLs, indices, seed, replication | database |
| `SlapdSchema` | schema definitions | schema set |

A `SlapdCluster` may span a **subset** of the mesh's sites (`spec.sites`), so
cluster X can run over sites A+B while cluster Y runs over A+B+C on the same
mesh.

### Mesh-scoped vs site-scoped

This is the rule the whole design turns on:

> **A mesh-scoped resource carries no per-site fields.**

All four kinds above are mesh-scoped. Every one of them must be
**byte-identical at every site**. Any per-site behaviour is expressed by
*naming* a site inside an otherwise identical object — never by editing the
object at one site.

`spec.seed` is the illustrative case. Exactly one site may create a database's
initial entries; the rest must receive them by replication. That is not
expressed by deleting the seed block at the other sites (which is how it used
to be done, and is how you get the silent corruption described under
[Seeding](#seeding-exactly-one-founder)) but by naming the founder:

```yaml
seed:
  site: site-a
  entries: [...]
```

Every site reads that same value, and every site but `site-a` finds it is not
itself and withholds.

**Where the per-site knowledge lives**, since it has to live somewhere: in the
**operator**, and nowhere else. Each site's operator is installed with its own
`siteName`, and that single fact is what lets it derive its `serverIDBase`, its
peer set, its network mode and its trust wiring from a `SlapdMesh` every site
holds identically (ADR-028 §4). No tool that renders or applies these objects
ever needs to know which site it is aimed at — which is why "apply the same
bytes everywhere" is a complete instruction, and why the Helm chart is packaging
rather than mechanism (see [The chart is packaging, not
mechanism](#the-chart-is-packaging-not-mechanism)).

The one genuinely per-site fact in the system is **"which of these sites am
I?"**, and it lives outside every CR — in the operator's own installation
config. See [Site identity](#site-identity-the-one-per-site-fact).

### What follows from it

Because the objects are identical everywhere, cross-site parity becomes a
question anyone can answer: *does it exist at this site, and does it hash the
same?* No field-by-field comparison to get wrong.

And because the operator knows the mesh and its own identity, it **derives**
the wiring rather than making you write it:

| Derived | From |
|---|---|
| `spec.replication.serverIDBase` | the site's `serverIDIndex × 16` |
| `spec.replication.externalPeers` | every other site the cluster spans |
| `spec.replication.network` | `mesh.network` |
| trust wiring (peer CA mounts) | each site's `caSecretName` |

Setting any of those by hand *alongside* `meshRef` is refused outright: the
cluster reports `MeshResolved=False` and reconciles nothing. That refusal is
deliberate — an ambiguous `serverIDBase` is how a serverID collision gets in
quietly, and slapd validates nothing there.

---

## The invariants

A multi-site directory works only while the sites agree on a set of facts.
Here they are, with who enforces each. The first four are **constructed** —
derived by the operator, so they cannot be wrong. The rest are **detected** —
properties of the artifact you apply, checked by hash and by tooling.

| Fact | Rule across sites | How it is held |
|---|---|---|
| `serverIDBase` | **differs** — one stride slot of 16 per site | derived from `serverIDIndex` |
| `externalPeers` | N×(N−1), full mesh | derived from `sites[]` |
| network mode | identical | derived from `mesh.network` |
| trust wiring (CA mounts) | N×(N−1) | derived from each site's `caSecretName` |
| `SlapdDatabase` name and `suffix` | identical | one chart, same values everywhere |
| `spec.replication.ridSegment` | identical per database across sites | one chart, same values everywhere |
| `spec.replication.ridSegment` | unique *between* databases within a site | chart render-time check **and** an operator refusal (ADR-031) |
| `mesh.ridLayout` | identical everywhere, or omitted everywhere | one chart, same values everywhere |
| every site's `serverIDIndex` | below `ridLayout.maxSites` | chart render-time check **and** a CEL rule on the mesh |
| `<db>-credentials` / `replication-password` | identical everywhere | provisioned out of band; the chart never generates one |
| `SlapdSchema` set | identical, or a superset everywhere | one chart, same values everywhere |
| `spec.seed` | exactly one site carries it | `seed.site` + the operator's evidence belt |

Two failure modes are worth stating plainly, because "the resource is simply
missing at one site" understates both:

- **A missing `SlapdDatabase` is not an absence, it is a broken link.** The
  other sites' syncrepl stanzas name that suffix; the search returns
  `noSuchObject`; a failed logbase search **halts** delta-syncrepl rather than
  degrading it. The link stops.
- **A missing `SlapdSchema` diverges the directory.** Entries replicate in
  carrying an objectClass that site does not know, the add fails, and that site
  silently lacks entries the others have.

Both are reasons to apply one chart everywhere rather than maintain per-site
manifests.

---

## Getting started

### 0. Prerequisites

- One Kubernetes cluster per site, each reachable with its own `kubectl`
  context.
- `helm`, `kubectl`, `openssl` and `yq` v4 on the machine you bootstrap from —
  the scripts below read `lab.yaml` with `yq`.
- A network path between sites for replication — either natively routed pod
  CIDRs (`pod-routed`, the default) or a dedicated Multus network
  (`multus`). See [Networking](#networking).
- Each site's Kubernetes API reachable from the other sites over that same
  network: peer discovery reads the remote API to find pod addresses.

### 1. Describe the lab in `lab.yaml`

Copy `lab.yaml.sample` and fill it in: one entry per site, carrying the site's
name, its `serverIDIndex`, its kube `context` (optional — defaults to the name)
and its `endpoint`, the API address reachable *from pods at the other sites*.
Everything below reads that file, so nothing asks you for a site twice.

Pick logical, stable names — `site-a`, `ams`, `fra`. They are matched
**verbatim**: trimmed of whitespace, never case-folded, so `site-a` and
`SITE-A` are two different sites.

Assign each a `serverIDIndex`. The site's `serverIDBase` is `index × 16`, and
each pod then gets `serverIDBase + ordinal + 1`.

**The stride is 16 so the number is readable where you actually read it.** A
serverID appears in exactly one place — the `#sid#` field of a CSN — and slapd
renders that field in hex. With a stride of 16 the site is the leading digit
and the pod ordinal the trailing one:

```
contextCSN (dc=second,dc=example,dc=net):
  20261005183045.802002Z#000000#001#000000   ← site 0, pod 0
  20261005183049.075984Z#000000#011#000000   ← site 1, pod 0
  20261005183050.304084Z#000000#021#000000   ← site 2, pod 0
```

Site index 12 reads as `c`, since the field is hex all the way; hand out
indices 0–9 first if that bothers you.

Indices must be **unique**, are bounded `0..255`, and gaps are legal. Retiring a
decommissioned site's index, rather than reusing it, is how you remove a site
without renumbering its neighbours. The index is declared and never inferred
from list position, because `olcServerID` is baked into every CSN a pod has
ever written: a site whose number moves files its future writes under a
different sid from its history.

In practice the binding ceiling is `mesh.ridLayout.maxSites` (default 12), not
255 — raise it (and renumber the mesh once) if you need more sites. The same
layout's `podsPerSite` is capped at **15**, because a site's pod ordinal 15
would take the serverID that is the next site's base.

### 1b. Write the two values files

`mesh-share-credentials.sh` reads the database names out of the directory values
file, so both files exist before the bootstrap runs, not after it:

```bash
./scripts/mesh-derive-topology.sh > values.topology.yaml   # generated from lab.yaml
$EDITOR values.directory.yaml                              # cluster, databases, schemas
```

What goes in each, and why they are two files, is [below](#4-the-two-values-files);
`charts/slapd-mesh/examples/three-site.yaml` is a complete example to start from.
If you would rather not keep a directory file yet, name the databases directly:
`mesh-share-credentials.sh --database example-db --database example-db2`.

### 2. Run the bootstrap

Seven steps, in this order. Each is re-runnable, each takes its site list from
`lab.yaml`, and every script has `--dry-run`. Nothing below asks you to name a
site twice — which matters, because the two names a site has (its identity and
its kube context) are easy to confuse and expensive to get wrong.

```bash
# (lab.yaml is step 1, above.)

# 2. Credentials — per database, IDENTICAL at every site (ADR-008).
./scripts/mesh-share-credentials.sh -f values.directory.yaml -n slaptain

# 3+4. A certificate per site, then every site's CA to all the others.
./scripts/mesh-establish-trust.sh -n slaptain --cluster slapd

# 5. RBAC + one kubeconfig Secret per ordered site pair, for peer discovery.
./scripts/mesh-authorize-peers.sh -n slaptain

# Steps 6 and 7 read their site list from lab.yaml. COPY THE WHOLE LINE
# STARTING AT `yq` — a copy that begins at `while` loses the pipe, and `read`
# then waits on your terminal, which looks exactly like a hang.
#
# 6. The operator, per site. siteName is the ONLY per-site argument anywhere —
#    and note it is the SITE name, while --kube-context is the CONTEXT. They
#    are different fields (context defaults to name, and in many labs differs),
#    so read both from lab.yaml rather than assuming one is the other.
yq -r '.sites[] | (.context // .name) + " " + .name' lab.yaml | while read -r ctx site; do
  helm --kube-context "$ctx" upgrade --install slaptain \
    oci://ghcr.io/chuck-chuck-chuck-net/charts/slaptain \
    -n slaptain-system --create-namespace --set "siteName=$site"
done

#    FROM A LOCAL BUILD instead of the published chart — the same step, against
#    the working tree and whatever images `make push` last pushed:
#
#      yq -r '.sites[] | (.context // .name) + " " + .name' lab.yaml |
#        while read -r ctx site; do
#          make operator-helm-install CONTEXT="$ctx" SITE_NAME="$site"
#        done
#
#    SITE_NAME exists because `make <target> --set siteName=…` cannot work:
#    make parses --set as its own option. HELM_ARGS takes anything else.
#    The make target also applies the CRDs, which `helm upgrade` never does.

# 7. The mesh itself, from the two files written in step 1b. The same two go to
#    every site, unchanged — that is the whole point.
yq -r '.sites[].context // .sites[].name' lab.yaml | while read -r ctx; do
  helm --kube-context "$ctx" upgrade --install ldap \
    oci://ghcr.io/chuck-chuck-chuck-net/charts/slapd-mesh \
    -n slaptain --create-namespace \
    -f values.topology.yaml -f values.directory.yaml
done

#    NOTE the chart keeps its SlapdDatabase and SlapdSchema objects when the
#    release is removed (helm.sh/resource-policy: keep). `helm uninstall ldap`
#    therefore takes the SlapdCluster and leaves your directories alone — the
#    PVCs were never Helm's either. Removing a database is a deliberate
#    `kubectl delete slapddatabase`, which is the point at which its
#    cleanupPolicy (ADR-005) is your decision rather than a side effect of an
#    uninstall. Set retainOnUninstall: false for a disposable install.
#
#    FROM A LOCAL BUILD, the counterpart of step 6's local variant:
#
#      yq -r '.sites[].context // .sites[].name' lab.yaml |
#        while read -r ctx; do make mesh-helm-install CONTEXT="$ctx"; done
#
#    Note there is no image tag anywhere in step 7, in either variant. The
#    chart leaves cluster.images empty so the OPERATOR defaults both data-plane
#    images to its own registry and tag — so step 6 already decided which slapd
#    runs here, and pinning images now would break that coupling.
```

Then `slctl inspect -n slaptain slapd` at each site. `MeshResolved=True` means the
operator found its mesh and derived its wiring; `ReplicationConverged=True` means
the databases agree.

Every data database starts read-only and is released once every declared site
has answered, even empty, so the founder's seed lands only when the last site
is up. A founder installed before its peer sites exist stays read-only until
they answer, or until you release it by hand:
[Databases start read-only](#databases-start-read-only).

**Optional: confine the operator.** Step 6 installs an operator that watches
every namespace. To confine it to the mesh's namespace, add
`--set 'watchNamespaces={slaptain}'` to step 6 at every site, with the namespace
created first. Peer discovery is unaffected: each site reads the others through
the kubeconfig Secrets of step 5, which live in that same namespace, and the
grant each remote site gave them. What confinement does and does not buy:
`charts/operator/README.md`, "Confining the operator to namespaces".

**Optional, 8. Monitoring.** Everything above is readable through `slctl` and CR
status alone. For Prometheus and Grafana, follow
[MONITORING.md](MONITORING.md#install) at **every** site, from a checkout whose
`monitoring/` matches the operator release you run. Monitoring is
site-local, so each site runs its own stack and scrapes only itself, and
nothing in it crosses a site boundary. It adds the operator chart's
`metrics.*` / `slapdPodMonitor.enabled` per site, and — for slapd's own load and
LMDB fill — `cluster.monitoring.enabled: true` in the shared mesh values, which
rolls every site's pods once.

### The chart is packaging, not mechanism

Worth being precise about, because it is easy to assume the Helm chart is what
makes a mesh coherent. It is not. **Nothing in `charts/slapd-mesh` renders
site-specifically** — the objects deliberately use no `.Release.Name` and no
`.Release.Namespace`, so three different release names produce a byte-identical
manifest:

```console
$ for n in slapd ldap prod; do helm template $n ./charts/slapd-mesh -f ... | sha256sum; done
f07435a697ecf46e557968a8acd9621a9d04b5099195d834f4f097bf4bc41be4  -
f07435a697ecf46e557968a8acd9621a9d04b5099195d834f4f097bf4bc41be4  -
f07435a697ecf46e557968a8acd9621a9d04b5099195d834f4f097bf4bc41be4  -
```

Every per-site fact is derived by the **operator**, from the `SlapdMesh` plus its
own `siteName` — `serverIDBase`, the peer set, the network mode, the trust
wiring (ADR-028 §4). Helm never knows which site it is rendering for, and cannot:
the site name is not in these values at all, it is on the operator's chart.

So what the chart buys is **packaging and the separation of values from
manifests**: a versioned OCI artifact you can pin and pull, one values file
instead of four documents, and the render-time checks that refuse a duplicated
`serverIDIndex` or a seeded database without `seed.site`. Real value, none of it
load-bearing. **A byte-identical plain manifest applied at every site would do
exactly as well**, and ADR-028 says as much about coherence:

> With a chart, coherence is established at apply time and verified afterwards.

Verified afterwards means the operator's parity condition and `slctl mesh verify`
(§6) — not Helm.

### Rendering once is the stronger option

Following from the above: if the render is identical by construction, then
rendering **once** and applying the same bytes everywhere is a better guarantee
than running `helm upgrade` three times, because three invocations can diverge
through a single stray `--set` at one site, and a divergence there is precisely
what the parity check exists to catch after the fact.

```bash
# Render once. This file IS the mesh-scoped artifact; hash it, commit it, review it.
helm template ldap oci://ghcr.io/chuck-chuck-chuck-net/charts/slapd-mesh   -n slaptain -f values.topology.yaml -f values.directory.yaml > mesh.yaml
sha256sum mesh.yaml

# Apply the same bytes at every site.
yq -r '.sites[].context // .sites[].name' lab.yaml | while read -r ctx; do
  kubectl --context "$ctx" apply -n slaptain -f mesh.yaml
done
```

The render-time checks still run (they are render-time), and there is no release
to `helm uninstall`, so the hazard the `resource-policy: keep` annotation exists
for does not arise at all. What you give up is `helm upgrade`'s diffing and
release history. This is also the shape a GitOps tool wants — note that under
Argo CD with `prune` enabled, removing a database from the values deletes its CR
just as an uninstall would, so mark the ones holding data non-prunable.

Both paths are supported. `helm upgrade --install` is the convenient one; this
one is the one whose artifact you can point at and say "these exact bytes went to
all three sites".

**Why the order.** Steps 2-5 are the imperative bootstrap: material the operator
needs to already exist. Step 7 is the declarative steady state. Within the
bootstrap, only one ordering is forced — CA distribution cannot run before every
site has a certificate, which is why `mesh-establish-trust.sh` does both and you do not
run them separately.

**Why credentials and certificates are separate scripts**, when both merely
create Secrets: the rules are opposite. A replication password must be
*identical* at every site: a consumer presents its own site's password, and the remote
pod checks it against its node-local `cn=repl-<db>,cn=slaptain-auth`, converged from
the remote site's Secret (ADR-027). A certificate
must *differ* per site, because it carries that site's names. `mesh-share-credentials.sh`
therefore adopts whatever the mesh already uses rather than generating per site —
get that wrong and replication fails with `err=49`, an authentication error that
sends you looking at TLS and firewalls.

**What is not automated**, and is not an oversight: the directory values file.
The cluster shape, the databases and the schemas are choices, not facts about the
lab, so no script can derive them. That file is yours.

`scripts/mesh-authorize-peers.sh` provisions the RBAC and the kubeconfig
Secrets for a set of sites. **Run it with no arguments**: it reads `lab.yaml`
(`$E2E_CONFIG`, else the repo root, else `--from-lab FILE`) and takes each
site's `name`, its `context`, and its `endpoint` — the API address reachable
*from pods at the other sites*, which on dual-homed nodes is not the address in
your kubeconfig. The Secrets are then named `<site>-kubeconfig`, exactly what
the operator derives from the mesh, so nothing needs pinning.

Naming sites explicitly still works — `CONTEXT=API_URL` pairs override the file
— but with no site name available the Secrets are named after the **kubectl
context**, and you must then set `kubeconfigSecret.name` on the mesh site entry
to whatever came out.

**Read it before you run it.** `--dry-run` prints every object it would create,
grouped by the cluster it would land on, and contacts nothing:

```bash
./scripts/mesh-authorize-peers.sh --dry-run -n slaptain \
    site-1=https://api.site-1.k8s.example:6443 \
    site-2=https://api.site-2.k8s.example:6443
```

Manifests go to stdout and the progress log to stderr, so it redirects like
`helm template`. Per site you get a Namespace, a ServiceAccount, a Role granting
`get`/`list` on pods **and nothing else**, and a long-lived token Secret; then
one kubeconfig Secret per ordered pair — N×(N−1), because every site needs its
own credential for every other. Each kubeconfig Secret is followed by its
payload decoded into comments, since base64 hides precisely the thing worth
looking at.

The tokens are placeholders. Minting one requires an API server, so a dry run
cannot produce a working credential and does not pretend to: the output shows
the shape faithfully and the secrets not at all. Applying it will not give you a
mesh.

cert-manager plus trust-manager for the CAs, and External Secrets or a
documented SOPS flow for the shared password, are the intended long-term tools
for this step; nothing in the operator requires them.

### 3. What the bootstrap created, and under which names

Each script above writes Secrets the operator then looks for BY NAME. When
something else owns the naming — trust-manager writes a Bundle where its own
resource says, External Secrets likewise — override it per site (`caSecretName`,
`kubeconfigSecret`) rather than renaming what they produced.

| Secret | Contents | Default name the operator looks for | Written by |
|---|---|---|---|
| this site's server cert | `tls.crt`, `tls.key`, optional `ca.crt` | whatever `cluster.ldap.tls.secretName` says | `mesh-establish-trust.sh` |
| every **other** site's CA | `ca.crt` | `<site>-ca` | `mesh-establish-trust.sh` |
| every **other** site's kubeconfig | `kubeconfig` | `<site>-kubeconfig` | `mesh-authorize-peers.sh` |
| each database's credentials | `root-password`, `replication-password` | `<database>-credentials` | `mesh-share-credentials.sh` |

Cross-site trust is pairwise and circular — site A needs site B's CA before site
B exists — so it is an imperative, one-off step and not something a reconcile
loop can establish. That is why these are scripts and not controller logic
(ADR-028 §7); cert-manager with trust-manager, and External Secrets or a
documented SOPS flow, are the intended long-term replacements. Nothing in the
operator requires either.

The `<database>-credentials` Secret must be **identical at every site**: the
replication bind password is one value mesh-wide. Create it **before** the
`SlapdDatabase`, or each site's operator generates a different random one and
every cross-site bind fails with `err=49`. `mesh-share-credentials.sh` exists to
make that true by construction — it adopts what the mesh already uses rather
than generating per site.

### 4. The two values files

The chart takes `mesh`, `cluster`, `databases` and `schemas`. They come from two
places because they have two different origins:

```bash
./scripts/mesh-derive-topology.sh > values.topology.yaml   # generated: mesh:
$EDITOR values.directory.yaml                              # yours: the rest
```

**`values.topology.yaml`** is a pure function of `lab.yaml` — sites, their
serverID indices, endpoints, the network mode. Regenerate it whenever the lab
changes; never edit it.

**`values.directory.yaml`** is the directory itself: the cluster shape, the
databases and the schemas. No script can derive these, because they are choices
rather than facts about the lab.

One file works just as well if you prefer — the split is about provenance, not
about helm. `charts/slapd-mesh/examples/three-site.yaml` is a complete working
example in a single file. The skeleton:

```yaml
mesh:
  name: slapd-mesh
  sites:
    - name: site-a
      serverIDIndex: 0
      endpoint: https://api.site-a.k8s.example:6443
    - name: site-b
      serverIDIndex: 1
      endpoint: https://api.site-b.k8s.example:6443
    - name: site-c
      serverIDIndex: 2
      endpoint: https://api.site-c.k8s.example:6443
  network:
    mode: pod-routed

cluster:
  name: slapd
  replicas: 3
  ldap:
    tls:
      enabled: true
      secretName: slapd-tls
  replication:
    enabled: true

databases:
  - name: example-db
    spec:
      suffix: "dc=example,dc=org"
      replication:
        ridSegment: 0
        deltaSync: true
      seed:
        site: site-a          # the founder, named — not edited in
        entries: [...]
```

Notice what is **not** in there: no `serverIDBase`, no `externalPeers`, no
network block on the cluster, no Secret, nothing derived from the Helm release
name. The chart refuses to render several classes of incoherent bundle
(duplicate index, duplicate `ridSegment`, a site index with no slot in the RID
layout, a selector naming an unknown site, a
seeded database with no `seed.site` once a second site is declared), so those
mistakes never reach a cluster.

You can verify the identical-everywhere property yourself:

```bash
helm template a ./charts/slapd-mesh -n ns-one -f my-mesh.yaml | sha256sum
helm template b ./charts/slapd-mesh -n ns-two -f my-mesh.yaml | sha256sum
```

The hashes must match.

---

## Site identity: the one per-site fact

`--set siteName=…` on the **operator's** chart. Not in any CR — putting it in
`SlapdMesh` would destroy the byte-identical property the whole design rests
on.

What the operator does with it:

- picks its own `serverIDIndex` out of `mesh.sites`, and therefore its serverIDs;
- builds its peer set as *every other site* the cluster spans;
- decides whether `seed.site` names it, and seeds or withholds accordingly.

**If it is wrong or missing**, in order of how bad:

| State | What happens |
|---|---|
| unset | `meshRef` cannot resolve: `MeshResolved=False` with reason `SiteIdentityMissing`, `phase: Error`, and nothing else is reconciled. A `seed.site` naming any site withholds — unreadable identity never counts as a match. |
| set to a name the mesh does not declare | The same shape, reason `SiteNotInMesh`. A loud error, never a silent default to the first site. |
| set to the *wrong* site's name (a name the mesh does declare) | **The dangerous one.** The site adopts another site's serverIDs. Two sites sharing one `serverID` collide in every `contextCSN`: slapd keeps the highest CSN per serverID, so each other's writes read as already-seen and some simply never propagate. slapd validates nothing here and no condition goes red. |

A stalled cluster is recoverable; a collided serverID is data quietly not
arriving. That is why the identity is the first thing to check when a mesh
misbehaves, and why the failure directions above are deliberately asymmetric:
anything the operator cannot read makes it do *nothing*, which is loud and
fixable.

---

## Networking

Set once, on the mesh, because two clusters on one fabric cannot sensibly
disagree about whether pod CIDRs are routed.

| Mode | Peers addressed by | Needs |
|---|---|---|
| `pod-routed` (default) | the pod's primary IP | pod CIDRs natively routed between sites ([ADR-016](adrs/adr-016-pod-routed-cross-cluster-replication.md)) |
| `multus` | the pod's `net1` IP | a NetworkAttachmentDefinition, referenced as `multusNetwork` ([ADR-007](adrs/adr-007-multus-replication-network.md)) |

Either way the operator **discovers** peer addresses by querying each remote
site's Kubernetes API with the kubeconfig Secret from step 2 — there is no
static address list to maintain, and none to go stale when a pod is replaced.
Discovery rides the operator's 60-second monitoring tick, so a replaced pod's
peers pick up its new address within roughly one to a few minutes rather than
instantly.

Cross-site connections are TLS: the consumer verifies the provider against the
distributed CA. It is not mutual TLS — peer *authentication* is the simple
bind, not the certificate.

---

## Seeding: exactly one founder

Exactly one site creates a database's initial entries. Name it with
`seed.site`; every other site withholds and receives the tree by replication.

If two sites seed the same suffix concurrently, one pod's suffix entry is
demoted to a permanent hidden **glue** entry. It is invisible to ordinary
searches (only a `ManageDsaIT` search reveals it), frozen at the winner's
`entryCSN` so every CSN health check reads clean — and every backup taken from
that pod is unrestorable. It does not heal, and there is no automatic repair;
the manual runbook is in
[ADR-025](adrs/adr-025-single-creator-seed-glue-suffix.md).

Three things stand between you and that:

1. **The chart refuses to render** a seeded database with no `seed.site` once
   the mesh declares more than one site.
2. **The operator's seed gate**: it compares `seed.site` against its own
   identity before opening any LDAP connection, so a non-founder never even
   dials a pod to seed.
3. **The operator's evidence belt**: a suffix entry whose creator is a foreign
   serverID withholds the seed regardless of what the spec says. The gate acts
   on what the spec *declares*; the belt on what the directory shows has
   already *happened*. Both fire.

`DataPresent` on each `SlapdDatabase` reports a glue suffix as
`False/GlueSuffix` if one ever does occur — see below.

## Databases start read-only

A pod that comes back without its data — rebuilt, its data volume lost, or
restored from a backup — keeps its serverID. If it takes a write before the
entries it wrote earlier are back, those entries never come back, and no CSN
check can see it ([ADR-036](adrs/adr-036-authorship-recovery-gate.md)). So such
a database starts with `olcReadOnly: TRUE` and the operator releases it once
every copy that may remember the pod's writes has answered and none is ahead:
the other read-write pods whose data volume exists, and at least one pod of
every declared site.

While it is held, `AuthorshipRecovered=False/Held` on the `SlapdDatabase` and
`status.authorshipHolds` name the pod, what it waits for and who reported it,
and the write endpoint skips it.

A held pod stays Ready and stays in the `<name>` Service: it answers searches
and binds, and refuses writes with `unwillingToPerform`. It also refuses its
peers' replication identities on that database, so no peer copies a partial
database from it; peers keep replicating from each other and retry it. A held
pod that is stopped while it refills starts its refill again from empty at
its next start ([SLAPD-BEHAVIOUR.md](SLAPD-BEHAVIOUR.md#a-pod-stopped-while-it-refills-from-its-peers-loses-entries-for-good)). Clients that write
through `<name>` therefore see a share of their writes refused while the hold
lasts, and must retry. For a rebuilt pod with its peers up, that is the length
of its first refresh.

Evidence that never arrives holds forever. A declared site that does not
answer at all (lost, cut off, or declared in the mesh before it is installed)
is a copy nobody can ask, and so is a local pod whose data volume exists and
whose slapd stays down. Nothing inside the site can tell whether such a copy
remembers writes the held pod no longer has. That decision is yours, and the
release is one LDAP modify per held pod and database.

### Releasing a held database by hand

**1. Read the hold.** Each entry of `status.authorshipHolds` is one held pod:

```bash
kubectl -n slaptain get slapddatabase <db> \
  -o jsonpath='{range .status.authorshipHolds[*]}{.pod}{"\t"}{.reason}{"\twaitingFor="}{.waitingFor}{"\treportedBy="}{.reportedBy}{"\tmissing="}{.missing}{"\n"}{end}'
```

The `AuthorshipRecovered` condition's message says the same in one line. The
reason decides what you do:

| `reason` | what it means | what to do |
|---|---|---|
| `Behind` | A copy the operator can read holds a later write under this pod's serverID than the pod does: `waitingFor` is that value, `reportedBy` the copy. The entries exist and are on their way. | **Wait. Never release.** A release here discards entries a reachable copy would have delivered. |
| `WitnessesMissing` | Every copy that answered is level with the pod or behind it. `missing` names the local pods and the sites that could not be asked. | Bring them back if you can: the operator releases by itself once they answer. Release by hand only when they will not come back, or were never installed. |

A `Behind` hold may list `missing` as well. It is still `Behind`.

**Check the pod has finished refilling.** A release tells slaptain the copy
is complete: after it, a stop no longer restarts the refill, and anything not
yet received is lost (it does not wait for the missing sites only). Compare
the pod's entry count with a peer's
(`slctl ldapsearch -n slaptain --pod <ordinal> -LLL -b <suffix> '(objectClass=*)' 1.1 | grep -c '^dn:'`,
the same against another pod), and wait until it stops rising.

**2. Save the status.** Once a pod is released its hold leaves the status, and
nothing else records which copies were never asked:

```bash
kubectl -n slaptain get slapddatabase -o yaml > authorship-holds-$(date -u +%Y%m%dT%H%M%SZ).yaml
```

Keep the file with the record of the incident.

**3. Find the database's entry on the held pod.** `cn=config` is per pod, and so
is the number in the entry's name; look it up on each pod you release:

```console
$ slctl ldapsearch -n slaptain --as config --pod <ordinal> -LLL \
    -b cn=config -s one '(olcSuffix=<suffix>)' dn olcReadOnly
dn: olcDatabase={2}mdb,cn=config
olcReadOnly: TRUE
```

**4. Release it.**

```bash
slctl ldapmodify -n slaptain --as config --pod <ordinal> <<'EOF'
dn: olcDatabase={2}mdb,cn=config
changetype: modify
replace: olcReadOnly
olcReadOnly: FALSE
EOF
```

Once per held pod and per database. The pod accepts writes at once. On its next
pass the operator reads `FALSE` as released: the hold leaves
`status.authorshipHolds`, the write endpoint takes the pod back, the operator
removes the clause that refused the replication identities and restores the
declared `olcDbNoSync`, and it does not set `TRUE` again.

**What a release means.** Entries the pod wrote before it lost its data, and
that only the copies you could not ask still hold, are lost for good. The pod's
next write puts its serverID ahead of them; when the missing copies return, no
provider sends an older entry under that serverID, and no CSN check shows the
gap. If those entries matter more than the outage, do not release: wait for the
missing copies, or restore from a backup that contains them
([BACKUP.md](BACKUP.md)).

A consumer-only cluster is read-only by mode, not held; there the operator
writes `TRUE` back.

---

## Checking that a mesh is healthy

Three layers, cheapest first. Run each **at every site**: the sites are
independent, so a green reading at one says nothing about its neighbours.

### 1. Is the mesh resolved?

```bash
kubectl get slapdcluster slapd -o \
  jsonpath='{.status.conditions[?(@.type=="MeshResolved")].status}{"\n"}'
```

`True` means this operator found the mesh, found itself in it, and derived its
wiring. Anything else and the cluster is reconciling **nothing** by design —
read the condition's `message`, which names the cause.

`slctl status` shows the same thing next to the phase and the resolved peers —
the mesh they came from, marked `(UNRESOLVED)` when they did not:

```
$ slctl status -n slaptain slapd
SlapdCluster: slaptain/slapd
────────────────────────────────────────
  Phase:              Running
  Age:                1m
  Replicas:           3/3 ready
  Read-Only:          1/1 ready
  TLS:                true
  Replication:        true
  Mesh:               slapd-mesh
    external peers are DERIVED from SlapdMesh "slapd-mesh" (ADR-028 §4) and do
    not appear in spec.replication.externalPeers; the 2 peer(s) below are read
    back from status.externalPeerStatuses, as of the operator's last status
    write.
  External Peers:
    site-2               discovery (3 pod(s))  Synced
    site-3               discovery (3 pod(s))  Synced
  Conditions:
    MeshResolved             True  (Derived)  cross-site wiring derived from SlapdMesh "slapd-mesh"
    Ready                    True  (AllReplicasReady)  3/3 replicas ready
    ReplicationConverged     True  (CSNsMatch)  all 3 pods report identical contextCSN for each of 2 databases
```

Its peer list is read back from `status.externalPeerStatuses`, i.e. from what
the operator actually applied, rather than re-derived by the CLI. That is the
point: a second opinion on a derivation whose output is baked into replicated
data would be free to disagree with the operator you are using it to debug. The
cost is freshness, bounded by the operator's last status write, and where the
identity cannot be determined the output says so (`LAST KNOWN`, `UNKNOWN, not
empty`) rather than showing an empty list.

### 2. Are the peers connected and current?

`status.externalPeerStatuses` carries one entry per derived peer:

```bash
kubectl get slapdcluster slapd -o jsonpath=\
'{range .status.externalPeerStatuses[*]}{.name}{"  "}{.replicationState}{"  "}{.discoveredProviders[*].address}{"\n"}{end}'
```

Shape of the output on a healthy three-site mesh, read at site 1 (one line per
remote site, addresses elided):

```
site-2  Synced  ["<pod-ip>","<pod-ip>","<pod-ip>"]
site-3  Synced  ["<pod-ip>","<pod-ip>","<pod-ip>"]
```

One entry per remote site, one discovered address per remote pod. A site whose
list is empty has not been discovered yet — check the kubeconfig Secret and the
network path to that site's API server.

| `replicationState` | Means |
|---|---|
| `Synced` | the peer answered and every database was read on both sides and is current |
| `Lagging` | the peer is behind |
| `PartiallyVerified` | at least one database yielded no readable `contextCSN` on one side of the comparison — `lastError` names the databases. That side may be **this** one: without a local baseline there is nothing to compare against, so read this site's own `ReplicationConverged` and `PodsResponsive` before suspecting the peer |
| `Unreachable` | the peer did not answer |

One caveat worth internalising: peer status is **consumer-side and
one-directional**, and CSN lag is only observable while writes are flowing. An
idle database reads `Synced` across a link that is in fact broken. Treat a
quiet mesh's green as "nothing has contradicted it", not as a probe.

### 3. Is the data actually there, on every pod?

```bash
kubectl get slapddatabase -o custom-columns=\
'NAME:.metadata.name,DATA:.status.conditions[?(@.type=="DataPresent")].status,REASON:.status.conditions[?(@.type=="DataPresent")].reason'
```

`DataPresent` is judged **per pod**, read-only replicas included, which is what
makes it catch things a suffix-level check cannot:

| Status / reason | Means |
|---|---|
| `True` / `RootEntryVisible` | every reached pod at this site serves the suffix |
| `False` / `GlueSuffix` | a pod's suffix entry is a ManageDsaIT-confirmed hidden glue entry — the ADR-025 corruption. Never transient. |
| `False` / `DataMissingOnPods` | some pods hide or lack the suffix while others serve it |
| `False` / `DataMissingOnReadOnlyPods` | only read-only pods are short. Legitimately transient during an RO initial sync — it gets its own reason precisely so an alert rule can give it a longer fuse than the others. |
| `False` / `DataMissing` | no reachable pod serves the suffix, and this database *has* held data before |
| `Unknown` / `NoDataYet` | no pod serves it and the database has never been seeded, restored or observed holding data — normal at a non-founder site right after install |
| `Unknown` / `NoReachablePod` | no pod could be reached; unreadable evidence, not a pass |

`DataPresent` is informational: it never triggers operator action (ADR-012). It
is what you alert on, not what heals you.

`ReplicationConverged` on the `SlapdCluster` is the in-site counterpart:
`contextCSN` agreement, judged per database, with `CSNQueriesIncomplete` when a
pod × database pair could not be read. Unreadable evidence never counts toward
a pass.

### Deeper: `slctl inspect`

```bash
slctl inspect -n slaptain slapd            # full per-pod report
slctl inspect -n slaptain slapd --short    # checks only; non-zero exit on failure
```

`--short` on a healthy three-site mesh, read at one site (some checks elided):

```
SlapdCluster: slaptain/slapd
Mesh:         slapd-mesh
────────────────────────────────────────
Checks:
  [OK  ] mesh-resolution          2 external peer(s) derived from SlapdMesh "slapd-mesh"
  [OK  ] rw-replica-count         3/3 ready
  [OK  ] suffix-visibility        2 database suffix(es): base entry visible on every queried pod
  [OK  ] suffix-uuid-agreement    2 database suffix(es): all pods agree on the base entry's entryUUID
  [OK  ] csn-convergence          2 database(s): all 4 pods report identical contextCSN for each
  [OK  ] syncrepl-stanza-count    RW: 4 each, RO: 3 each
  [OK  ] external-syncrepl        all RW pods have stanzas for all 2 external peers
  [OK  ] cross-site-csn           all external peers report Synced
  ...
17 passed, 0 warnings, 0 failed
```

It queries every pod over LDAP and runs the consistency checks — CSN
convergence per database, topology, stanza counts, suffix visibility and suffix
UUID agreement (the ADR-025 probes), and mesh resolution. `--short` is the CI
shape; it exits non-zero when a check fails.

`slctl inspect` compares **runtime state within one site over LDAP**. It does
not compare specs across sites — that is a different job, and for now it is the
hash comparison in step 4 of the install plus reading the same `kubectl get`
at each site.

---

## Operating a mesh

### Adding a site

1. Add it to `lab.yaml` with a fresh `serverIDIndex` — never a retired one.
2. Re-run the bootstrap. All four scripts are re-runnable and converge on the
   new site list: existing certificates are left alone, the new site's CA is
   distributed to the others (and theirs to it), new kubeconfig pairs appear,
   and `mesh-share-credentials.sh` copies the passwords the mesh ALREADY uses
   rather than minting new ones — which is the step that would otherwise break
   replication with `err=49`.
3. Install the operator at the new site with its own `siteName`.
4. Regenerate `values.topology.yaml` and apply both values files **everywhere**.

During the rollout the sites run different generations of the mesh — site A
already knows a site that site B does not. That is expected and tolerated:
mesh changes are additive, and a site that has not yet heard about a peer
simply does not have a stanza for it. Nothing breaks; the link comes up when
both ends know about each other.

Adding a peer changes the pod template (the new peer's CA mount), so the
`SlapdCluster` rolls its pods. Not a data event, but not invisible either.

### Removing a site

Drop it from `lab.yaml`, regenerate the topology, and apply **everywhere**; do
not reuse its `serverIDIndex`.
Every remaining site's syncrepl stanza for it disappears on the next reconcile
— the operator watches the mesh object, so this does not wait for a resync —
and the pods roll to drop the now-unused CA mount.

### Changing a database or a schema

Edit the directory values file and apply it at every site. The invariant table above
is the checklist for what must not end up differing.

### Turning on the purge rotation

`cluster.rotation` (ADR-037) goes in `values.directory.yaml` alongside the rest of
the cluster shape, and is applied **everywhere** like every other value in this
chart:

```yaml
cluster:
  rotation:
    enabled: true
    slotLength: "6h"      # required when enabled; there is no default
```

`charts/slapd-mesh/examples/rotation.yaml` is that block as a stackable overlay.

**Do not declare `cluster.accesslogPurge.interval` with it.** Those are the two
mutually exclusive forms of one decision — *when* the purge runs — and setting both
is refused by name (`RotationConfigured=False/ScheduleDeclaredTwice`). Under
rotation the interval is `replicas × slotLength`; form A is for a mesh that wants a
different sweep rate without the stagger:

```yaml
cluster:
  accesslogPurge:
    interval: "12h"       # every pod sweeping together; no write endpoint
```

What each database KEEPS is still the database's, and is unaffected by either form:
`databases[].spec.replication.accesslogPurge.retention` (ADR-024 R6).

It carries no per-site field and must never grow one. Every site derives the same
grid from the same `cluster.replicas`, which is what keeps the invariant table
above true of it. Two sites rotating on different grids would each still be
internally correct, so nothing in the mesh would report the divergence.

The grid is nevertheless per **site**: each site's `<cluster>-write` Service moves
over that site's own read-write pods, and there is no mesh-wide write endpoint. A
write sent to another site lands there, as it always has — a mesh accepts writes at
any provider, and `<cluster>-write` is a recommendation, not an enforcement. Point
each site's clients at that site's `<cluster>-write` for writes; reads stay on
`<cluster>`.

It helps clients whose connections are short-lived relative to `slotLength`, since
a Service steers new connections and never re-wires an established one. Sizing, the
image prerequisite and the condition reasons are in
[TUNING.md](TUNING.md#the-purge-rotation-what-the-operator-checks-and-what-it-only-reports).

Nothing about the rotation changes the pod template, so turning it on rolls no pod —
unlike adding a peer.

### Reinstalling a site (and the trap in doing it by halves)

Deleting the `SlapdCluster` garbage-collects the Secrets it owns — including
`<name>-config-password`, which holds the `cn=config` admin password. The PVCs
are deliberately **not** owned, so `/config` survives with the OLD password
hashed into it. Reinstall into the same namespace and the operator generates a
fresh password, which every pod then rejects:

```
cn=config bind failed: LDAP Result Code 49 "Invalid Credentials"
```

The cluster looks healthy while being unconfigurable. Pods run and are ready,
the data is intact and replicating, `contextCSN`s converge, peers report
`Synced` from the operator's last good status — but nothing can be written to
`cn=config`, so `slctl inspect` reports zero syncrepl stanzas, `multiProvider`
unset, and missing external stanzas. Those three are one failure wearing three
hats.

There is no repair: changing the password in `cn=config` requires binding to
`cn=config`. Either keep both halves together, or discard both:

```bash
kubectl delete ns <namespace>            # takes the PVCs and the Secret together
# or, keeping the namespace:
kubectl delete slapdcluster <name> -n <ns>
kubectl delete pvc -n <ns> -l app.kubernetes.io/instance=<name>
```

ADR-012 has the rule; this is what skipping its second line costs.

### Blast radius

One bad mesh definition applied everywhere hits every site at once, where
per-site manifests would have localised the mistake. That is the trade: more
visible, and more dangerous. The chart's render-time checks exist to catch the
classes of mistake that are worth catching before they fan out.

---

## Backup and restore across a mesh

Backups are per-site and per-database — a `SlapdBackup` runs against the
cluster it names. See [Backup & Restore](BACKUP.md).

Two mesh-specific notes:

- **`SlapdRestore` is a rollback only on an isolated cluster.** On a mesh
  member, the peers immediately replay the newer changes you just rolled back,
  so it is a local re-seed rather than a rollback. A true mesh-wide rollback is
  a human runbook.
- **`bootstrapFrom` across a mesh is argued, not measured.** Restore loads
  every pod directly with offline `slapadd`, and `slapcat` preserves
  `entryUUID` and `entryCSN`, so N sites restoring one artifact should produce
  identical entries rather than the independent creations that cause an
  ADR-025 glue suffix. That reasoning has never been exercised end to end. Do
  not let a first production install be the thing that tests it.

---

## Related

- [ADR-028](adrs/adr-028-mesh-scoped-vs-site-scoped.md) — the mesh layer, and what "mesh-scoped" means
- [ADR-025](adrs/adr-025-single-creator-seed-glue-suffix.md) — single-creator seeding, and the glue suffix
- [ADR-017](adrs/adr-017-bare-integer-serverid.md) — the serverID arithmetic
- [ADR-016](adrs/adr-016-pod-routed-cross-cluster-replication.md), [ADR-007](adrs/adr-007-multus-replication-network.md) — the two network modes
- [ADR-008](adrs/adr-008-csn-monitoring-credentials.md) — what CSN monitoring can and cannot see
- [ADR-019](adrs/adr-019-per-database-accesslog.md) — why a missing database halts replication
- [`charts/slapd-mesh/README.md`](../charts/slapd-mesh/README.md) — chart reference
- [Backup & Restore](BACKUP.md), [Tuning & Sizing](TUNING.md), [Monitoring](MONITORING.md)
