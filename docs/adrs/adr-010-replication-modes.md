# ADR-010: SlapdCluster Replication Modes (peer / consumer-only)

**Status:** Accepted
**Date:** 2026-05-04
**Accepted:** 2026-05-13 — implemented and e2e-verified (`tests/e2e/migration_test.go`, 6/6 specs green)

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **`spec.replication.mode` selects `peer` (default) or `consumer-only`** on the same RW
  StatefulSet; only `cn=config` differs.
- **`peer`:** accesslog and syncprov overlays on the data DB, `olcMultiProvider: TRUE`, an
  accesslog DB, stanzas to N-1 in-cluster peers plus every `ExternalPeer`.
- **`consumer-only`:** no accesslog or syncprov overlay, no accesslog DB,
  `olcMultiProvider: FALSE`, `olcReadOnly: TRUE` (writes get `unwillingToPerform`), stanzas to `ExternalPeer`s only.
  Requires `replication.enabled: true` and at least one external peer; incompatible with
  `readReplicas > 0`.
- **Promotion and demotion are in place**, gated on every pod being Ready, with data and PVCs
  preserved. Each direction raises a condition asking the external side to add or drop its
  reciprocal stanzas (`ReplicationModePeerWiringRequired`,
  `ReplicationModeDemoteWiringRequired`); demotion waits for that side to stop consuming.
- **`spec.replication.enabled` is a creation-time declaration and a one-way on-ramp**, not a
  pause switch (2026-10-07). `false → true` is supported. `true → false` is a half-teardown
  nothing rejects: overlays go and the accesslog DB is dropped, while `olcSyncRepl` and
  `olcMultiProvider` stay. The demotion path is `mode: consumer-only`, which keeps
  `enabled: true` so the stanza set converges.
- **No disable path is built.** A real teardown would be an ADR of its own; the
  observability half (a condition for stanzas left while `enabled` is false) is a backlog
  item.
- **Rejected:** reusing `readReplicas` plus `ExternalPeer` — promotion would replace the
  StatefulSet and re-sync all data over the WAN.
- **Status:** implemented and e2e-verified (`tests/e2e/migration_test.go`, 6/6).
- **Open:** the stanza-left-behind condition; demotion is impossible once the external
  source is retired.
- **Related:** ADR-003, ADR-004, ADR-005, ADR-008, ADR-011, ADR-013, ADR-026, ADR-031.

## Context

Slaptain today supports exactly one replication topology: every RW pod is a full
multi-master peer. Each pod runs `accesslog` + `syncprov` overlays, has
`olcMultiProvider: TRUE` on the data DB, and consumes from every in-cluster peer plus
declared `ExternalPeer`s. The result: writes accepted on any pod propagate everywhere.

This is the right default once a cluster is "the" authoritative source. It is the
**wrong** default during a hot migration from an external LDAP cluster (e.g. prod
VMs), for two reasons:

1. **Write-history forking.** If prod and slaptain both accept writes during dual
   running, two independent CSN trees exist. Bidirectional syncrepl converges them,
   but every conflict resolution is one more thing that can go wrong, and confidence
   that no writes were lost requires per-DN auditing across both sides.

2. **Initial refresh asymmetry.** Slaptain joining prod's mesh as a peer means prod
   needs to know about slaptain's pods (reciprocal stanzas, ServerIDs added to
   `olcServerID` list) *before* slaptain starts producing accesslog entries — otherwise
   slaptain's first writes are not propagated to prod.

The clean answer: slaptain has a *consumer-only* mode that pulls from prod via
`ExternalPeer` without advertising itself as an authoritative source. Once initial
refresh completes and prod is ready to receive from slaptain, the cluster is
*promoted* to *peer* mode in place — no data re-sync, no StatefulSet replacement.

## Options Considered

### Option A: Reuse `readReplicas` + `ExternalPeer` (rejected)

Treat the consumer-only cluster as a stack of read-only replicas (the existing
`spec.readReplicas` machinery), with their syncrepl source pointed at prod via
`ExternalPeer`.

**Rejected.** RO StatefulSet pods are structurally not RW peers. To "promote" the
cluster at cutover, we would tear down the RO StatefulSet and stand up a new RW
StatefulSet. That means:

- Re-syncing all data from scratch over the WAN. For prod-scale (≈10M entries,
  ≈100GB+), this is hours of WAN traffic at the most sensitive moment of the
  migration.
- Two periods of vulnerability instead of one (initial refresh, then re-sync after
  promotion).
- StatefulSet identity churn (PVC names, pod ordinals) at cutover, which is exactly
  when we want maximum stability.

The RO StatefulSet's purpose is in-cluster read scale-out. Repurposing it for
cross-cluster migration confuses two unrelated concerns.

### Option B: Mode flag on SlapdCluster (chosen)

Add `SlapdCluster.spec.replication.mode: peer|consumer-only` (default `peer`). The
*same* RW StatefulSet runs in either mode; what differs is the cn=config state
(overlays, `olcReadOnly`, syncrepl stanzas). Promotion is an in-place reconfiguration
of cn=config — data on disk and PVC identity are preserved.

**Chosen.** Promotion is fast, reversible, and observable via the existing CSN
monitoring. The data DB content does not change when overlays are toggled; only
metadata in cn=config does.

## Decision

`SlapdCluster.spec.replication.mode` selects the replication mode. Two values:

### `peer` (default — current behavior)

Per pod (in cn=config):

- Data DB: `overlay accesslog`, `overlay syncprov`, `olcMultiProvider: TRUE`,
  `olcReadOnly: FALSE` (or unset).
- Accesslog DB: `overlay syncprov` with `olcSpNoPresent: TRUE`,
  `olcSpReloadHint: TRUE`.
- Syncrepl stanzas: N-1 in-cluster peers + every declared `ExternalPeer`.

This is the existing behavior; nothing changes for clusters without `mode` set or
with `mode: peer`.

### `consumer-only`

Per pod (in cn=config):

- Data DB: **no `accesslog` overlay**, **no `syncprov` overlay**, `olcMultiProvider`
  may be TRUE or FALSE (irrelevant when readOnly is set), **`olcReadOnly: TRUE`**.
- Accesslog DB: **not provisioned** (init container skips it under `consumer-only`).
- Syncrepl stanzas: **only `ExternalPeer`** stanzas. **No in-cluster mesh** — pods
  do not pull from each other; each pod independently consumes from the configured
  external peer(s).

The cluster appears to clients as read-only. Writes are rejected with
`unwillingToPerform`. The cluster is observable: reads work normally, monitoring and
the operator's CSN checks function unchanged.

### In-place promotion: `consumer-only → peer`

When the operator observes `mode` change from `consumer-only` to `peer`, it:

1. Adds the accesslog DB on each pod (init-container path is not invoked at runtime;
   the operator performs the equivalent operations via LDAP modify on cn=config).
   **Note:** this requires the operator to run the same logic the init container
   currently runs at first boot. We will refactor that logic out of `bootstrap.sh`
   into the operator (or into a shared helper invoked by both) as part of the 2.3
   implementation. (See "Consequences" for why this is acceptable scope.)
2. Adds `overlay accesslog` + `overlay syncprov` to the data DB.
3. Drops `olcReadOnly: TRUE` from the data DB.
4. Adds in-cluster syncrepl stanzas (one per peer pod).
5. Surfaces a `Condition: ModePromoted=True` and a `ReplicationModePeerWiringRequired`
   condition that explicitly requests the **prod side** to add reciprocal stanzas
   and slaptain ServerIDs to its `olcServerID` list. This is the human handoff in
   the migration runbook.

After step 5, slaptain pods are technically advertising as providers, but until prod
adds its reciprocal stanzas, no prod node consumes from them. Once prod is wired up,
bidirectional replication begins automatically.

### In-place demotion: `peer → consumer-only`

The reverse, for rollback:

1. Surface a `ReplicationModeDemoteWiringRequired` condition asking prod to drop
   reciprocal stanzas pointing at slaptain ServerIDs.
2. Once prod has stopped consuming, the operator removes in-cluster syncrepl stanzas,
   sets `olcReadOnly: TRUE`, removes the syncprov + accesslog overlays from the data
   DB, drops the accesslog DB.
3. The cluster is now consumer-only again.

The asymmetry (we wait for prod's confirmation before demoting) prevents a window
where prod still consumes from slaptain after slaptain has stopped accepting writes.

### Validation rules

- `mode: consumer-only` requires `replication.enabled: true` AND at least one
  `externalPeers` entry. Without external peers, consumer-only is meaningless.
- `mode: consumer-only` is incompatible with `readReplicas > 0`. Read-only replicas
  exist to scale read traffic in a peer-mode cluster; in consumer-only mode the
  whole cluster is already read-only.
- Mode transitions are gated by all pods being Ready. A partial cluster cannot
  promote or demote — the operator requeues until every pod is reconcilable.

### Status

```yaml
status:
  replicationMode: peer|consumer-only        # observed mode (may lag spec during transition)
  conditions:
    - type: ReplicationConverged             # existing, unchanged
    - type: ModeTransition                   # True during in-place promotion/demotion
      reason: PromotingToPeer|DemotingToConsumerOnly|Stable
    - type: ReplicationModePeerWiringRequired   # set when consumer-only→peer, expects prod-side action
    - type: ReplicationModeDemoteWiringRequired # set when peer→consumer-only, expects prod-side action
```

## Consequences

- **In-place promotion preserves all data on disk.** The MDB files in `/data` and
  `/accesslog` (the latter only after promotion) are not touched during mode
  transitions. The data DB content's CSN history is preserved; the cluster's
  contextCSN does not jump.
- **Consumer-only is genuinely safe to roll back.** During Stage 1 of the hot
  migration (slaptain consumes from prod), tearing down the slaptain cluster has
  zero effect on prod, because no node on prod consumes from slaptain.
- **The operator gains a runtime cn=config rewrite path.** Today, accesslog setup
  happens once in the init container (per-pod, on first boot). For 2.3, the operator
  must apply the same configuration *to a running pod*. This is a net-positive
  refactor — the init container's logic becomes operator logic with init-container
  re-invocation as a fallback — but it is non-trivial scope to call out.
- **Read-only consumer mode is exposed to clients.** While in `consumer-only`,
  attempts to write to slaptain via its Service get `unwillingToPerform`. This is
  the desired behavior during Stage 1 (clients still write to prod). At Stage 3, as
  clients are flipped, they must already be configured to talk to slaptain *and*
  the cluster must already be promoted to peer.
- **`olcMultiProvider` flag is unaffected.** The flag stays TRUE in both modes; what
  changes is whether writes are accepted (gated by `olcReadOnly`) and whether
  changes are advertised (gated by overlay presence).
- **Validation rules cannot be enforced for legacy clusters.** A SlapdCluster
  created on an older operator without `mode` defaults to `peer` on upgrade. No
  data migration is required.
- **Reversibility window during cutover.** Demotion requires prod to first stop
  consuming from slaptain. If prod is already retired (Stage 4+ in the hot
  migration runbook, ADR-011), demotion is no longer possible — the only path
  forward is to keep the cluster in peer mode. The hot migration runbook flags this
  explicitly.

## Related

- ADR-003: Operator owns all syncrepl configuration (mode flag is a controller
  concern, not a chart concern)
- ADR-004: Multi-resource CRD architecture (mode lives on SlapdCluster, not
  SlapdDatabase, because it affects the whole cluster's replication shape)
- ADR-008: CSN monitoring uses replication bind credentials (works identically in
  both modes)
- ADR-011: Hot migration topology contract (consumes this ADR's mode-transition
  semantics)

## Amendment, 2026-10-07: `replication.enabled: false` is not the demotion path

This ADR designs demotion as a *mode* transition, `peer → consumer-only`. It did
not say anything about the field one layer up, `spec.replication.enabled`,
because at the time nobody expected it to be read as a switch. It is, and the
question came up directly: "why would anyone ever set `replication.enabled:
false`? To stop replication for maintenance?"

**No. It is a creation-time declaration — "this cluster is standalone" — and a
one-way on-ramp.** The default is `false`; `false → true` on a live cluster is
designed, supported and covered by `scaleup_test.go`. Since the ADR-013
amendment of the same date it also rolls no pod.

**`true → false` on a live replicated cluster is a half-teardown.** Nothing
rejects it (there is no admission webhook), and what the operator then does is
split across two code paths that are gated differently:

| | on `enabled: false` |
|---|---|
| syncprov overlay on the data DB | **removed** — `wantsSyncProv` includes `Replication.Enabled` |
| accesslog overlay | **removed** |
| accesslog DB `cn=accesslog-<db>` | **dropped — the change journal is destroyed** |
| `olcSyncRepl` stanzas | **left in place** — step 10 is `if enabled { … }` with no else |
| `olcMultiProvider` | **left `TRUE`** — only ever written on the enabled path |

Every pod is left consuming from peers that no longer serve syncrepl, which
surfaces as slapd's *"got search entry without Sync State control"*. Replication
stops, but by breaking rather than by being switched off, and the journals do
not survive it.

**Why the asymmetry exists, and why it is not simply a bug to patch.** Removing
stanzas is not the mirror image of writing them. `olcSyncRepl` is installed with
one atomic Replace, so converging a shorter set *is* a deletion of live
replication — the hazard ADR-031 decision 6 is built around, and the reason
every withhold in the SlapdDatabase controller is written to leave the pod's
stanzas alone. A disable path would have to perform exactly the destructive
write that every other path is careful not to perform, on node-local `cn=config`
state, with no confirmation that the operator is the only writer (ADR-026 R2).
The overlay teardown predates that caution and does not share it.

`mode: consumer-only` has none of this problem because it keeps
`enabled: true`: `reconcileReplication` still runs and *rewrites* the stanza set
(in-cluster providers emptied, `olcMultiProvider: FALSE`, data DB
`olcReadOnly: TRUE`). The set converges instead of being abandoned. That is why
it is the demotion path and `enabled` is not.

### Decision

Document the one-way door; do not implement a disable path on speculation.
Recorded here, in the field's own description (so `kubectl explain` carries it),
and as a backlog item for the observability half — a condition that notices pods
still carrying stanzas while `enabled` is false, which the operator can see,
since it already reads every pod's `cn=config` every pass.

A real teardown stays unbuilt until someone needs to un-replicate a cluster.
When that day comes it is an ADR of its own and not a quiet addition: ADR-005 is
the standing lesson that teardown of replicated state is where this codebase
goes wrong, and it went wrong there undetected for a year.

### Related

- ADR-013 amendment 2026-10-07 — the on-ramp stopped rolling pods, which is what
  prompted the question.
- ADR-031 decision 6 — a short stanza set is a deletion; the withhold rule.
- ADR-026 R2 — do not destroy shared `cn=config` state on evidence the operator
  does not own.
- ADR-005 — the cleanupPolicy teardown that could not delete what it existed for.

## Amendment 2026-12-13: corrections

- Consequences, "`olcMultiProvider` flag is unaffected. The flag stays TRUE in both
  modes", and Decision, `consumer-only`, "`olcMultiProvider` may be TRUE or FALSE": the
  operator writes `olcMultiProvider: FALSE` in consumer-only mode and `TRUE` in peer mode
  (`operator/internal/controller/slapddatabase_controller.go:2753-2755`). The 2026-10-07
  amendment states this correctly; the flag changes with the mode.
