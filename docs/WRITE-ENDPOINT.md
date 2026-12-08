# The Single Write Endpoint

A slaptain cluster is multi-master: every read-write pod accepts writes, and
delta-syncrepl merges what they accept. The deployment we recommend sends all
writes to **one** of them. `spec.singleWriter` publishes a Service that does
that, and keeps it working when the writer goes away.

Design record: [ADR-055](adrs/adr-055-single-writer-endpoint.md).

## Why one writer

- **No conflicting writes.** When two pods modify one entry within a
  replication round trip, delta-syncrepl merges them per attribute; where both
  changed the same attribute, one change survives and the other is gone
  without a report ([ADR-038](adrs/adr-038-delta-syncrepl-is-what-we-build.md)).
  One writer has nothing to merge.
- **A rebuild can only lose what the rebuilt pod wrote**, and a pod that never
  took a write has nothing of its own to lose
  ([ADR-036](adrs/adr-036-authorship-recovery-gate.md)).

## Turning it on

```yaml
apiVersion: ldap.chuck-chuck-chuck.net/v1alpha1
kind: SlapdCluster
spec:
  singleWriter:
    enabled: true
```

Through the charts: `singleWriter.enabled: true` in `charts/slapd`,
`cluster.singleWriter.enabled: true` in `charts/slapd-mesh`.

No patched image is needed. Off by default: until you set it, nothing changes
and no Service is created.

The operator then publishes `<cluster>-write`, a Service selecting exactly one
read-write pod by `statefulset.kubernetes.io/pod-name`. It answers on the same
ports as `<cluster>` and honours `spec.service.type`. Send writes to
`<cluster>-write`; reads stay on `<cluster>` (or `<cluster>-readonly`).

## How the writer is chosen

A pod is **eligible** when it is Ready, not terminating, and holds none of the
cluster's databases read-only under the authorship gate.

- A new endpoint selects the lowest-ordinal eligible pod.
- The writer **stays** on its pod while that pod is eligible.
- When it is not, the writer moves to the lowest-ordinal eligible pod.
- It **does not move back** when the old pod returns.
- When no pod is eligible, the selector stays where it is. The Service then
  has no endpoints and starts working again the moment that pod is Ready.

The Service's selector is the record of who the writer is:

```bash
kubectl get svc -n <ns> <cluster>-write \
  -o jsonpath='{.spec.selector.statefulset\.kubernetes\.io/pod-name}{"\n"}'
```

The condition `SingleWriterSelected` on the SlapdCluster says the same, or why
no pod could be chosen:

| Reason | What it means |
|---|---|
| `Selected` | names the pod the endpoint selects |
| `NoEligibleWriter` | no pod is eligible; the message names each pod and why it was passed over (`no pod`, `terminating`, `not Ready`, an authorship hold). The selector is unchanged |
| `WriteEndpointDeclaredTwice` | `spec.rotation` moves the endpoint too; see below |

Every move is logged once by the operator, naming the pod it left and why.

## A move is a routing change

Every read-write pod is a provider, so a move promotes nothing and fences
nothing. A Kubernetes Service steers **new** connections and never re-wires an
established one, so:

- **Clients must re-dial to follow a move.** A pooled connection to a writer
  that went away fails, and the client reconnects to the new one.
- A connection held to a writer that is alive but no longer Ready keeps
  writing there until it closes. Those writes are legal and replicate like any
  other; for that overlap the cluster has more than one writer, which it always
  allows.

How soon the writer moves is how soon the pod's state changes. Measured on a
single-node, three-pod lab:

| writer | pod state change | selector moved |
|---|---|---|
| deleted | terminating at once | about 1 s after the delete |
| stopped answering LDAP (all slapd threads halted) | NotReady after about 62 s, the readiness probe's budget ([ADR-030](adrs/adr-030-readiness-means-slapd-answers.md)) | about 65 s after the halt |

In both cases the old pod came back Ready and the writer stayed where it had
moved.

The Service is updated early in the operator's pass and the condition at its
end. While a pod is not answering LDAP the pass takes longer, so
`SingleWriterSelected` can name the old writer for a short while after the
selector has moved (about 20 s in the measurement above). The selector is
authoritative.

## Per site

On a multi-site mesh each site's operator chooses its own writer among its own
pods, so there is one `<cluster>-write` per site. One writer for the whole mesh
is the clients' choice of site, by DNS or a load balancer pointed at one
site's `<cluster>-write`.

## With the purge rotation

| `spec.rotation` | result |
|---|---|
| off | the single writer drives `<cluster>-write` |
| `mode: PurgeOnly` | purges are staggered; the single writer drives `<cluster>-write` |
| `mode: PurgeAndWrite` (the default) or `WriteOnly` | refused: both would drive one Service. `SingleWriterSelected` and `WriteEndpointRotating` read `False/WriteEndpointDeclaredTwice`, and the endpoint keeps the selector it has |

See [`PURGE-ROTATION.md`](PURGE-ROTATION.md).

## Turning it off

Unsetting `enabled` (or setting it `false`) widens `<cluster>-write` to every
read-write pod. The Service is not deleted, so clients that follow it keep
writing.
