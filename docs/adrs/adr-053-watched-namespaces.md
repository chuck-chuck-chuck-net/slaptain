# ADR-053: The operator can be confined to a list of namespaces, and the namespace is the boundary

**Status:** Accepted 2026-12-13 (was Proposed): shipped in v0.7.0. The cluster-wide default's Secret verbs are checked by every e2e run; the confined mode by its gated e2e (`E2E_WATCH_NAMESPACES=1`) on a single-site lab cluster, not by the three-site run.
**Date:** 2026-12-07

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **The default stays cluster-wide.**
- **`watchNamespaces` on `charts/operator` confines the operator:** the same
  ClusterRole, one RoleBinding per listed namespace, no ClusterRoleBinding;
  the manager sets `cache.Options.DefaultNamespaces`. Leader election stays in
  the release namespace.
- **The namespace is the boundary.** Pod creation reaches every Secret of a
  watched namespace, so the directory belongs in a namespace of its own.
- **No reference crosses a namespace**; new fields keep it so.
- **Secret verbs are `get`, `list`, `watch`, `create`, `patch`** in both modes;
  the chart's ClusterRole is generated from the kubebuilder markers.
- **Rejected:** narrower verbs or `resourceNames`; the operator binding itself
  (`bind`/`escalate`); watched namespaces as the default (silent); several
  instances on disjoint namespaces (shared CRDs).
- **Status:** Accepted 2026-12-13 (was Proposed): shipped in v0.7.0. The cluster-wide default's Secret verbs are checked by every e2e run; the confined mode by its gated e2e (`E2E_WATCH_NAMESPACES=1`) on a single-site lab cluster, not by the three-site run.
- **Open:** a CR in an unwatched namespace is ignored without a word; adding a
  namespace takes a `helm upgrade` and a restart.
- **Related:** ADR-007, ADR-018, ADR-027, ADR-028, ADR-044.

## Context

The operator runs under one ClusterRole bound by one ClusterRoleBinding.
On `secrets` it holds `get`, `list`, `watch`, `create`, `update`, `patch` and `delete`
in every namespace of the cluster.

Two facts shape what can be done about that.

**`delete` on Secrets is granted and never used.**
No code path deletes a Secret: what the operator creates carries a controller reference
and the garbage collector removes it with its owner.
The verb arrived because one kubebuilder marker
(`slapdcluster_controller.go`, `services;secrets;configmaps`) grants the three kinds together.

**Inside a namespace, the Secret verbs are not the boundary.**
The operator creates StatefulSets and Jobs, and anything that can create a pod
can mount any Secret of that namespace into it.
Narrowing `secrets` to `get` on named objects would change the role's text and not its reach.
Kubernetes RBAC cannot filter by label either:
ADR-044's label filter decides what the operator *caches*, not what it is *allowed* to read,
and its cache-miss fallback reads from the API server with whatever the role grants.
The unit RBAC can actually confine is the namespace.

### Audit: what the operator reads, and where

Every reference the operator follows was traced to the namespace it is resolved in
(commit `03b3a72`).

| Reference | Resolved in |
|---|---|
| `<name>-config-password`, `spec.ldap.cnConfigCredentials.secretName` | the SlapdCluster's namespace |
| `<db>-credentials`, `SlapdDatabase.spec.credentials.secretName` | the SlapdDatabase's namespace |
| TLS Secret (`spec.ldap.tls.secretName`, ADR-029 gate) | the SlapdCluster's namespace |
| S3 credentials (`SlapdBackup`, `SlapdScheduledBackup`, `bootstrapFrom`, `SlapdRestore`) | the referencing CR's namespace |
| `SlapdUser.spec.password.secretRef` (ADR-060) | the SlapdUser's namespace |
| `externalPeers[].bindPasswordSecretName` | the SlapdCluster's namespace |
| `externalPeers[].discovery.kubeconfigSecret` | the SlapdCluster's namespace (documented on the type) |
| `externalPeers[].discovery.namespace` | the **remote** cluster, through the remote kubeconfig — not this operator's grant. The remote side grants a namespaced Role (`pods: get, list`, `scripts/mesh-authorize-peers.sh`) |
| `meshRef`, `clusterRef`, `databaseRef`, `backupRef` | the referencing CR's namespace |
| PVC probe (ADR-036 local witnesses) | the SlapdCluster's namespace |
| Pod lists (status, ADR-037 write endpoint), Job reaping (ADR-018) | `InNamespace(<CR namespace>)` |
| Leader election | the operator's release namespace, already a Role (`charts/operator/templates/role.yaml`) |

The operator reads no cluster-scoped object: no Node, Namespace, CRD or webhook.
Every rule in its role is for a namespaced kind.

## Options considered

| Option | Why not |
|---|---|
| Cluster-wide only, as today | Correct as the default and the ecosystem's (OLM v1 recommends `AllNamespaces`), but it leaves an administrator no way to keep the operator out of namespaces that hold nothing of ours. |
| Narrower verbs or `resourceNames` on `secrets` | Pod creation reaches every Secret of the namespace anyway (above). `resourceNames` cannot restrict `create` at all. |
| The operator creates its own RoleBindings as CRs appear | Needs `bind`/`escalate` on RBAC, which is more authority than the problem it solves. |
| Watched namespaces as the **default** | A CR in an unlisted namespace is then ignored without a word (ADR-044 rejected it as the memory fix for the same reason). The confinement is the administrator's choice, so they should make it on purpose. |
| Several operator instances owning disjoint namespace sets | They share one cluster-scoped CRD set, so every instance has to agree on the schema and the versions drift. Not supported; the setting confines one operator, it does not partition a cluster. |

## Decision

1. **The default stays cluster-wide.** An install that sets nothing renders the same
   ClusterRole and ClusterRoleBinding as before.
2. **`watchNamespaces` on `charts/operator` confines the operator.** A non-empty list renders
   the *same* ClusterRole, bound by one RoleBinding in each listed namespace and no
   ClusterRoleBinding. A ClusterRole bound through a RoleBinding grants its rules in that
   namespace only, so the permissions are written once and granted per namespace.
   The manager receives the list and sets controller-runtime's `cache.Options.DefaultNamespaces`,
   so its informers list only those namespaces; ADR-044's label filter applies inside them unchanged.
   Leader election stays in the release namespace. The release namespace is watched only when
   it is listed.
3. **The namespace is the boundary, and the documentation says so.** Inside a watched namespace
   the operator can read every Secret, by the argument above. The directory belongs in a
   namespace of its own; a namespace shared with other workloads extends the operator's reach
   to their Secrets, and no role the operator could hold prevents that.
4. **No reference crosses a namespace.** Every Secret, CR and object the operator follows is
   resolved in the referencing CR's own namespace, as the audit found. New API fields keep it
   that way: a field naming an object elsewhere would break decision 2 for every confined install.
   A reference into *another cluster* goes through that cluster's own credentials and grant.
5. **The operator is granted only the Secret verbs its code uses**, in either mode:
   `get`, `list`, `watch`, `create`, `patch`. No code deletes or updates a Secret — it creates
   two (`<name>-config-password`, `<db>-credentials`) and merge-patches labels onto one it owns
   (ADR-044). The kubebuilder marker that granted `services;secrets;configmaps` together is split.

## Consequences

- **A CR in an unwatched namespace does nothing, and nothing says so.** The operator has no
  right to write its status there, by construction. This is the behaviour of every operator
  that offers the mode; the chart's value documentation and `docs/` state it.
- **Adding a namespace is a `helm upgrade` and an operator restart.** controller-runtime fixes
  the cache's namespaces at start (ADR-044).
- **A listed namespace without its binding stops all reconciliation, and the pod looks healthy
  while it does.** Measured on a lab cluster with one RoleBinding deleted by hand: the manager
  logs `forbidden … in the namespace "<ns>"` for every kind it watches there, reconciles
  nothing in *any* namespace (controller-runtime starts no controller before every cache has
  synced), stays Ready 1/1 holding the leader lease, and exits after the two-minute cache-sync
  timeout with an error that names a kind but not the namespace, then crash-loops. The
  forbidden lines are where the namespace is named. The chart renders the list and the
  bindings from one value, so only a hand-built or hand-edited install gets here; a
  `helm upgrade` recreates the binding. Through the chart, a name that is not a namespace
  fails the upgrade at the RoleBinding before the Deployment changes, and set directly on the
  Deployment it stops the manager at start, naming the value.
- **A compromised operator is a compromised directory, in either mode.** It holds the
  `cn=config` and data admin passwords by design (Credential & Password Architecture), as every
  database operator holds its database's superuser. Confinement bounds the damage to the
  directory's namespaces; it cannot bound it further.
- **The chart's ClusterRole rules are generated from the markers**, synced from
  `operator/config/rbac/role.yaml` as the CRDs are, so `make verify-generated` catches a chart
  that no longer matches the code. Until now the chart restated the rules by hand and nothing
  compared the two (`docs/BACKLOG.md`); decision 5 is the first change that would have needed
  both edited. Generating them also retires three places where the hand-written copy had
  drifted from the markers: it granted create, update, patch and delete on `slapdmeshes` and
  `slapdrestores`, which the operator only reads (it writes a SlapdRestore's status, never the
  object, and neither kind owns anything), and it lacked the `slapdmeshes/status` grant the
  markers carry.
- **e2e:** a confined install over two namespaces, one listed and one not, asserts that the
  operator reconciles in the listed one and that its service account is refused a Secret read
  in the other. The refusal assertion goes red against today's cluster-wide install first.

## Related

- ADR-044 — the label-filtered cache; filters memory, not authority, and rejected watched
  namespaces as the *default*
- ADR-018 — co-located Jobs, created in the CR's namespace
- ADR-007, ADR-028 — cross-cluster discovery, authorised by the remote cluster's namespaced Role
- ADR-027 — the node-local replication identity, whose credentials Secret is per database and per namespace
