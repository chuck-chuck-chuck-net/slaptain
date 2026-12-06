# ADR-053 implementation plan: watched namespaces

Design: `docs/adrs/adr-053-watched-namespaces.md`. This plan orders the work; the ADR decides it.

## Shape, and the simpler alternative it was costed against

The whole feature is one list, carried from a chart value to an environment variable to
controller-runtime's `cache.Options.DefaultNamespaces`, plus the RoleBindings that grant it.
It adds **no persistent state**, no CRD field and no reconcile logic. The simplest design that
would also work is exactly that, so the plan holds the feature to it: any milestone that grows
a new type, a status field or a controller change is out of shape and comes back for review.

Names follow the ecosystem: the environment variable is `WATCH_NAMESPACE`
(comma-separated, the operator-sdk convention CloudNativePG also uses), the chart value is
`watchNamespaces` (a list). Unset or empty means every namespace, which is today's behaviour.

## Milestones

| | Milestone | Owns | Depends on |
|---|---|---|---|
| M1 | Secret verbs, and the chart's rules generated from the markers | `operator/internal/controller/*` (rbac markers only), `operator/config/rbac/`, `charts/operator/templates/clusterrole.yaml`, `charts/operator/files/` (new), `Makefile` (manifests/sync targets), `hack/verify-generated.sh` | — |
| M2 | The manager reads `WATCH_NAMESPACE` | `operator/cmd/main.go`, `operator/internal/controller/cache.go` (+ test) | — |
| M3 | The chart value, the bindings, and a live confined install | `charts/operator/` (except files M1 owns), `Makefile` `helm-lint` shapes | M1, M2 |
| M4 | e2e: refused outside, reconciling inside | `tests/e2e/`, `tests/e2e.sh`, `tests/README.md` | M3 |
| M5 | User documentation | `docs/` user guides, `charts/operator` value docs, `CHANGELOG.md`, `CLAUDE.md` | M3 (may run beside M4) |

M1 and M2 touch disjoint files and run in parallel. Each milestone is reviewed and committed
before a dependent one starts.

### M1 — Secret verbs, and the chart's rules generated from the markers

- Split the `services;secrets;configmaps` marker so Secrets carry exactly the verbs the code
  uses (ADR-053 decision 5). Verify "the code uses" by reading every Secret write path,
  not by the absence of a `Delete` grep hit alone.
- The chart's ClusterRole restates `role.yaml` by hand (`docs/BACKLOG.md`). Rather than editing
  both, sync the generated rules into the chart the way the CRDs are synced
  (`charts/operator/files/manager-rules.yaml`, included by the template), so
  `make verify-generated` covers the chart from then on (decided; ADR-053 Consequences).
  Mark the `docs/BACKLOG.md` entry done.
- **Red first:** the drift check goes red on a marker change that the chart does not follow,
  before the sync makes it green. A rendered-chart assertion that Secrets carry no `delete`
  goes red against today's chart.

### M2 — The manager reads `WATCH_NAMESPACE`

- A pure function turns the variable into the namespace set (trim, drop empties, dedupe;
  empty → nil = all namespaces) and `CacheOptions` puts it into `DefaultNamespaces` beside
  ADR-044's `ByObject` filter, which must survive unchanged.
- Leader election is untouched (release namespace, already a Role).
- **Red first:** table test on the pure function and on `CacheOptions` against a stub.
- The manager logs the namespace set it watches at start, one line, so a confined install
  says so in its own log.

### M3 — The chart value, the bindings, and a live confined install

- `watchNamespaces: []` in `charts/operator/values.yaml`, documented beside the key:
  empty → ClusterRoleBinding as today; non-empty → no ClusterRoleBinding, one RoleBinding per
  namespace to the same ClusterRole, and `WATCH_NAMESPACE` on the Deployment.
  The ADR's three caveats go beside the key: the namespace is the boundary, a CR elsewhere is
  ignored silently, adding a namespace is an upgrade plus restart.
- `make helm-lint` gains a confined render shape.
- **First live integration (gate):** install the operator confined to two namespaces on a lab
  cluster, apply a SlapdCluster in a listed and in an unlisted namespace, and debug to green:
  the listed one reaches Running, the unlisted one is untouched, and
  `kubectl auth can-i get secrets --as=system:serviceaccount:<ns>:<sa> -n <unlisted>` is `no`.
  Anything this surfaces lands here, before M4 automates it.
  Needs an explicit go/no-go for the cluster and its restoration afterwards.

### M4 — e2e: refused outside, reconciling inside

- Ungated, in every run: the operator's service account cannot `delete` Secrets
  (SubjectAccessReview), covering M1 on the real cluster.
- A confined profile (`E2E_WATCH_NAMESPACES=1`): `e2e.sh` installs the operator with
  `watchNamespaces` = the test namespace; the spec asserts the account is refused a Secret read
  in a second namespace, and that a SlapdCluster applied there gets no StatefulSet within a
  bounded wait.
- **Red first:** both refusal assertions observed red against the cluster-wide install.

### M5 — User documentation

- Where the operator chart is documented for users: what confinement does and does not buy,
  the dedicated-namespace recommendation, and the three caveats. `CHANGELOG.md` entry for the
  dropped verb and the new value. `CLAUDE.md` chart/RBAC notes.

## Checkpoints

At each milestone boundary the orchestrator records lines added versus replaced, new state
(expected: none) and new failure modes (expected: one, the forbidden-at-start case for a
hand-built install, ADR-053 Consequences), and whether the shape still earns it.
