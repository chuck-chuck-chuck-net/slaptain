# slaptain

Helm chart for the slaptain Kubernetes operator — manages `SlapdMesh`,
`SlapdCluster`, `SlapdDatabase`, `SlapdSchema`, `SlapdBackup`,
`SlapdScheduledBackup`, `SlapdRestore`, and `SlapdUser` custom resources that make up a
multi-master OpenLDAP deployment. This chart installs the operator itself (CRDs,
RBAC, and the manager Deployment) — it does not deploy an LDAP cluster. For
that, see the `slapd` chart (one site) or `slapd-mesh` (a whole
multi-site mesh).

This README documents chart usage only. For concepts (replication model,
credential architecture, backup/restore, ADRs) see the project's top-level
`README.md` and `docs/` — not duplicated here.

## Installing

```bash
helm upgrade --install slaptain oci://ghcr.io/chuck-chuck-chuck-net/charts/slaptain \
  -n slaptain-system --create-namespace
```

This installs the CRDs, RBAC (ClusterRole/ClusterRoleBinding + Role/RoleBinding),
ServiceAccount, and the operator Deployment. The operator then watches every
namespace; `watchNamespaces` confines it to a list (below).

### CRDs are only installed on first install

Helm installs a chart's `crds/` directory **only on the first `helm install`**,
never on `helm upgrade`. If you upgrade the chart to a version that adds or
changes a CRD, the cluster's CRDs will be missing the change unless you apply
them yourself:

```bash
kubectl apply --server-side -f https://raw.githubusercontent.com/chuck-chuck-chuck-net/slaptain/main/charts/operator/crds/<file>.yaml
```

or, from a checked-out copy of the repository:

```bash
kubectl apply --server-side -f charts/operator/crds/
```

(In the project repository itself, `make operator-crd-apply` does this, and
`make operator-helm-install` runs it automatically before the Helm upgrade.)

### Confining the operator to namespaces

By default the operator watches every namespace, through a ClusterRoleBinding.
`watchNamespaces` confines it to a list (ADR-053):

```bash
kubectl create namespace ldap
helm upgrade --install slaptain oci://ghcr.io/chuck-chuck-chuck-net/charts/slaptain \
  -n slaptain-system --create-namespace --set 'watchNamespaces={ldap}'
```

The chart then renders the same ClusterRole, bound by one RoleBinding in each
listed namespace and no ClusterRoleBinding, and passes the list to the manager
as `WATCH_NAMESPACE`, so its informers list only those namespaces. Outside them
the operator reads and writes nothing but its leader-election lease, which stays
in the release namespace.

**The namespace is the boundary.** Inside a watched namespace the operator can
read every Secret: it creates StatefulSets and Jobs, and anything that creates a
pod can mount any Secret of its namespace, so no narrower Secret grant would
change its reach. Give the directory a namespace of its own; a namespace shared
with other workloads extends the operator's reach to their Secrets.

**It does not make the operator less trusted.** The operator holds the
`cn=config` and data admin passwords by design, as every database operator holds
its database's superuser, so a compromised operator is a compromised directory
in either mode. Confinement bounds the damage to the directory's namespaces.

What to know before you set it:

- **A SlapdCluster in a namespace not listed is ignored, and nothing says so** —
  not even its status, which the operator has no right to write there.
- **The release namespace is watched only if listed.** Put the directory
  elsewhere, or list the release namespace too.
- **Each namespace must exist before the install.** A name that is not a
  namespace fails the `helm upgrade` at its RoleBinding, before the Deployment
  changes.
- **Changing the list is a `helm upgrade`, and the operator restarts.** The
  manager fixes its watched namespaces at start.
- **Every listed namespace needs its RoleBinding.** The chart renders the list
  and the bindings from one value, so this only happens to an install built or
  edited by hand. Measured with one binding deleted: the operator reconciles
  nothing in *any* namespace, stays Ready holding the leader lease, names the
  namespace only in its `forbidden … in the namespace "<namespace>"` log lines,
  and after the two-minute cache-sync timeout exits with an error that names a
  kind but not the namespace, then crash-loops. `helm upgrade` recreates the
  binding.
- **Mesh peer discovery is unaffected.** The operator reads a remote site
  through that site's kubeconfig Secret, which lives in the SlapdCluster's own
  namespace, and the remote site's own grant (`docs/MULTI-SITE.md`).
- **One operator per cluster.** The setting confines an operator; it does not
  partition a cluster between several. They would share one set of CRDs.

## Values

| Key | Default | Description |
|---|---|---|
| `siteName` | `""` | **The single per-site value in the whole system**, and the only argument that differs between sites: which site of the `SlapdMesh` this operator runs at. It lives here rather than in any CR because every mesh-scoped resource is applied byte-identically everywhere (ADR-028). Empty is legal and simply disables mesh features — that is what a single-site deployment wants. Two sites sharing a name collide their serverID stride slots, which slapd does not validate. |
| `clusterDomain` | `""` | Kubernetes cluster DNS domain used to build pod FQDNs (serverID URLs, syncrepl provider URIs, operator→pod connections). Empty auto-discovers from the operator pod's `/etc/resolv.conf`; set explicitly for a non-standard domain or when running the operator off-cluster. |
| `watchNamespaces` | `[]` | Namespaces the operator is confined to. Empty watches every namespace through a ClusterRoleBinding; a list binds the same ClusterRole by one RoleBinding per listed namespace. Each must exist before the install, and the release namespace is watched only if listed. See [Confining the operator to namespaces](#confining-the-operator-to-namespaces). |
| `image.repository` | `ghcr.io/chuck-chuck-chuck-net/slaptain/operator` | Operator image repository. |
| `image.tag` | `""` | Image tag. Empty falls back to the chart's `appVersion` (set at package time from the git tag, matching the published image tag). |
| `image.pullPolicy` | `IfNotPresent` | Image pull policy. |
| `imagePullSecrets` | `[]` | Image pull secrets for private registries. |
| `replicas` | `1` | Operator Deployment replica count. |
| `resources` | `limits: {cpu: 500m, memory: 128Mi}`, `requests: {cpu: 10m, memory: 64Mi}` | Operator container resource requests/limits. |
| `serviceAccount.create` | `true` | Create a ServiceAccount for the operator. |
| `serviceAccount.name` | `""` | Override the ServiceAccount name (defaults to the release fullname). |
| `nodeSelector` | `{}` | Node selector for the operator pod. |
| `tolerations` | `[]` | Tolerations for the operator pod. |
| `affinity` | `{}` | Affinity rules for the operator pod. |
| `leaderElection.enabled` | `true` | Enable controller-runtime leader election (needed when `replicas > 1`). |
| `metrics.enabled` | `false` | Enable the operator's metrics endpoint. When enabled, a Service is created and `--metrics-bind-address` is set on the manager. |
| `metrics.port` | `8080` | Metrics endpoint port. |
| `metrics.service.type` | `ClusterIP` | Type of the metrics Service. ClusterIP plus the `ServiceMonitor` is the recommended setup: each site's own Prometheus scrapes its own operator. The endpoint is plain HTTP with no authentication, so any other type widens its exposure beyond what `networkPolicy` can restrict. |
| `metrics.service.nodePort` | `""` | Fixed node port, honoured only when `metrics.service.type` is `NodePort`. Empty lets Kubernetes allocate one. |
| `metrics.serviceMonitor.enabled` | `false` | Create a Prometheus Operator `ServiceMonitor`. Requires `metrics.enabled=true` and the Prometheus Operator CRDs. Sets `honorLabels: true`, because the operator's series carry their own `namespace` and `pod` labels; without it Prometheus renames them `exported_*` and every query written against them comes back empty. |
| `metrics.serviceMonitor.interval` | `30s` | Scrape interval. |
| `metrics.serviceMonitor.scrapeTimeout` | `10s` | Scrape timeout. |
| `metrics.serviceMonitor.labels` | `{}` | Extra labels on the `ServiceMonitor` (e.g. to match a Prometheus Operator `serviceMonitorSelector`). |
| `multus.network` | `""` | Attach the operator pod to a Multus replication network (`namespace/name` or `name`). Required for `ExternalPeer` discovery mode. |
| `slapdPodMonitor.enabled` | `false` | Create a Prometheus Operator `PodMonitor` for the slapd exporter sidecar (port `metrics`) on every pod labelled `app.kubernetes.io/name: slapd`. Requires the Prometheus Operator CRDs. It ships in this per-site chart, not in `slapd`/`slapd-mesh`, because the mesh chart renders identically at every site and a site without the CRDs would fail it. Targets get `job="slapd-exporter"`, `cluster` (the pod's `app.kubernetes.io/instance` with a trailing `-readonly` stripped) and `role` (`readonly` or `readwrite`). A SlapdCluster whose own name ends in `-readonly` is misreported as the read-only fleet of the name without it — don't name one that way. |
| `slapdPodMonitor.interval` | `30s` | Scrape interval. |
| `slapdPodMonitor.scrapeTimeout` | `10s` | Scrape timeout. |
| `slapdPodMonitor.labels` | `{}` | Extra labels on the `PodMonitor` (e.g. to match a `podMonitorSelector`). |
| `slapdPodMonitor.namespaceSelector` | `{any: true}` | Which namespaces to look for slapd pods in. Narrow with `{matchNames: [...]}`. |
| `networkPolicy.enabled` | `false` | Create a `NetworkPolicy` restricting the operator's metrics port to namespaces labelled `metrics: enabled`. Requires `metrics.enabled=true`. Label the namespace your Prometheus runs in (`kubectl label namespace monitoring metrics=enabled`), or the policy shuts it out too. It does not cover the slapd exporter's port. |

See `values.yaml` for the authoritative defaults and inline comments.

## Further reading

- Local development and running the operator against a kubeconfig: `docs/DEVELOPMENT.md`
- Supported OpenLDAP versions: `docs/OPENLDAP-VERSIONS.md`
- Project `README.md` and `docs/adrs/` for architecture and design decisions
