# Authorship Gate Implementation Plan (ADR-036)

A pod rebuilt under its old serverID never gets back the entries it wrote
itself if anything writes to it before it has caught up, and no CSN check can
see the loss. This plan implements the fix: a data database is born read-only
and released once every witness has shown that the pod's own history is back.

Read [ADR-036](adrs/adr-036-authorship-recovery-gate.md) first, including its
2026-12-02 amendment, which says where each decision lands in the code and
refines who counts as a witness. This plan implements the ADR and does not
re-argue it.

## Where this stands

| phase | what it is | state |
|---|---|---|
| 1 | the release predicate, as a pure function | landed 2026-12-02: `decideAuthorship` (`authorship_gate.go`), 20 cases shown red against a hold-everything stub, three rules mutation-checked |
| 2 | born read-only, released in one place, the condition, the write endpoint | landed 2026-12-03. Single site: the e2e red on the previous operator (0 of 200 back, and no `AuthorshipRecovered` condition), green on the gate (trigger refused while held, released 52 s after the cuts went, 200 of 200 back, the hold reported with the right serverID and reporter). Three-site mesh: 115/1 at `9802274`; the first mesh cycle found that a witness without the database counted as missing, which held every database added to a running mesh (fixed, ADR-036 amendment of 2026-12-03). The one failure, `startup-config`, read a pod seconds after restarting it and passed 3/3 run alone |
| 3 | the init container stamps a lost data volume | landed 2026-12-03 (`authorship_stamp.py`): planner table red against a stub, the real `slapcat`/`slapmodify` path run in the init image; the e2e scenario with only the data volume lost red on the previous images (the write landed, nothing held), green on the mesh at `4f0f736` (refused, then 200 of 200) |
| 4 | the restore Job stamps what it loads | landed 2026-12-03, validated 2026-12-04: the init image's stamp between wipe and load; unit red for absence and, by mutation, for placement. The mesh e2e `restore_authorship_test.go` (site 1 restored in place while cut off from the other sites by the lab's fault hook) was red on `9802274`, before the stamps (the restored pod-0 took a write at once and nothing was held), and green on `4f0f736` and `5bf87ee` (refused while held, every entry written after the artifact back after the heal) |
| 5 | the undecidable case: released by hand | documented 2026-12-06 (ADR-036 amendment of that date): the runbook in `docs/MULTI-SITE.md`; `readOnlyWrite` never writes over `FALSE` in peer mode (`TestReadOnlyWrite`). No dedicated e2e: to the operator a hand release is its own release |

Phases 2 to 4 change the replication path, so each gets a mesh cycle before
merge, or its commit says plainly that multi-site is unvalidated.

## Phase 1: the predicate

`authorshipVerdict(own sid, local contextCSN, witnesses) → Release | Hold{reason, waitingFor, missing}`,
a pure function in `operator/internal/controller/`.

- **Witness inventory** is an input, assembled by the caller (phase 2):
  - local ordinals `k ≠ own`, `k < spec.replicas`, with a data PVC: each
    answered (with a vector, or `noSuchObject`) or missing;
  - per declared remote site: the pods that answered, or none;
  - read-only pods that answered (positive evidence only; unreachable ones are
    not listed).
- **Release** when every local witness answered, every declared site has at
  least one answering pod, and no answer carries a `contextCSN[s]` above the
  local one. No witness at all releases (green-field, single pod, every
  volume lost on a single site).
- **Hold** otherwise, carrying what the condition will say: the highest
  `contextCSN[s]` seen and who reported it, and the witnesses that did not
  answer.
- CSNs compare as fixed-width strings per sid; `csnSID` (`seed_withhold.go`)
  already extracts the sid.

**Red first:** the table is written from the ADR before the function exists,
and includes positive controls that must **release** (green-field, every
witness behind or equal, a remote site answering `noSuchObject`, a scaled-away
ordinal not listed), so a hold-everything implementation cannot pass.

## Phase 2: born read-only, released in one place

1. **`createDatabase`** puts `olcReadOnly: TRUE` into the ADD on read-write
   pods, in peer mode as well as consumer-only.
2. **`ensureReadOnly`** stops writing `FALSE` unconditionally. Desired is
   `consumerOnly ∨ (current = TRUE ∧ ¬released)`, one predicate, one writer of
   the attribute. A pure `desiredReadOnly(consumerOnly, current, verdict)`
   carries the decision and is unit-tested red first.
3. **Release on the same connection.** The pass that finds `olcReadOnly: TRUE`
   in peer mode reads the local `contextCSN` on that connection, gathers the
   witnesses, and sends the `FALSE` modify on that same connection. Evaluated
   in the same pass as the ADD, so green-field adds no latency.
4. **Witness gathering** reuses what exists: `queryContextCSN` (`csn.go`) for
   local and RO pods; `externalPeerProviders` and `externalPeerPassword`
   (`slapddatabase_controller.go`) for remote sites; a PVC lookup for the
   local inventory.
5. **The condition** `AuthorshipRecovered` on the SlapdDatabase:
   `False/Held` with pod, serverID, target `contextCSN[s]` and missing
   witnesses; `True` once nothing is held. A structured status list of held
   pod ordinals goes beside it, for the cluster controller to read.
6. **The write endpoint** fills `heldReadOnly` in `eligibleForWrites`
   (`writeservice.go`) from that list, so the rotating writer skips a held pod.

**Red first (e2e):** `tests/e2e/authorship_gate_test.go`. Writing early on a
rebuilt pod-0 is not enough: measured green on current code, because a write
landing mid-refresh loses nothing (ADR-036 amendment of 2026-12-03). The spec
builds the lag with NetworkPolicies on three RW pods: pod-0 writes while
slapd-2 is cut off, so its entries reach slapd-1 only; slapd-1 then refuses the
rebuilt pod-0, whose only provider is slapd-2; pod-0 takes a write; the cuts go;
the entries must come back. The cuts select pods by a role label the spec sets,
because Cilium leaves the StatefulSet's per-pod labels out of identity, and the
cut is proven with a canary entry before the spec relies on it.

## Phase 3: the init container stamps a lost data volume

On a read-write pod, before slapd starts: every database on the `data-dirs`
list whose `cn=config` entry exists and whose directory holds no `data.mdb`
gets `olcReadOnly: TRUE` via `slapmodify -n 0`. A planner in
`images/openldap/init/startup_config.py` (or a sibling module beside it)
decides from the `slapcat -n 0` dump, the list and the directory state; the
stamp reads back or the pod fails (ADR-034). The auth and accesslog databases
are not on the list and are never touched.

> Built as `authorship_stamp.py`. Since ADR-056 the shared `slapcat`/`slapmodify`
> helpers it uses live in `offline_config.py`; `startup_config.py` is gone.

**Red first:** a `test_startup_config.py` case for the planner (an entry with
no `data.mdb` gets the stamp; one with data, and one already `TRUE`, do not);
then an e2e that deletes **only** pod-1's data PVC, writes on first acceptance,
and asserts pod-1's own entries return. Red on current code: today that pod is
writable from its first instant.

## Phase 4: the restore Job stamps what it loads

`restore_job.go`'s load step (the `loadData` pods, where `cn=config` is
mounted) writes `olcReadOnly: TRUE` after `slapadd`, offline, with the same
read-back rule. Wipe-only pods (read-only fleet) are untouched.

**Red first:** a unit test on the generated script; then, on a mesh, a
`SlapdRestore` at one site, a write on first acceptance, and an assertion that
entries the restored pods authored after the artifact, held only by the other
sites, come back. Single-site: the restore completes and the gate releases at
once, which the existing restore specs then cover.

## Phase 5: the undecidable case is released by hand

A hold whose witnesses can never answer is decided by a human (ADR-036
decision 5, as amended 2026-12-06). The release is `olcReadOnly: FALSE`
written to the database's entry in the held pod's `cn=config`, as the config
admin, once per held pod and database. The operator adds nothing for it: the
predicate of phase 2 already reads `FALSE` as released and never writes over
it in peer mode, and the hold's reason already says whether a release is ever
right (`WitnessesMissing`) or never (`Behind`). The runbook is in
`docs/MULTI-SITE.md`, "Databases start read-only".

**No dedicated e2e.** To the operator a hand release is its own release, and
`TestReadOnlyWrite` pins that `FALSE` is never written over in peer mode (red
under a mutation that re-gates a released database). A mesh spec that rebuilt
one pod inside a site cut could not build the hold it needed: the rebuilt pod
gets no syncrepl stanzas while a peer site is unresolved (ADR-031, amendment of
2026-12-06) and is held `Behind`, not `WitnessesMissing`.

## What does not change

`cn=config` stays node-local, and the RID scheme, serverID derivation, stanza
shape, credential model, PVC layout and pod template stay as they are. A
database that exists before the upgrade is `FALSE` and is never re-gated.

**One RBAC addition.** The witness inventory needs `get` on
`persistentvolumeclaims`, which the operator does not hold today (it never
touched a PVC: the StatefulSet owns them). Phase 2 adds it as a kubebuilder
marker, regenerates `role.yaml` and the chart copy, and decides how the read
avoids a new cluster-wide informer: a direct read through the API reader, or
a cache entry filtered on the cluster label (ADR-044), whichever the
StatefulSet-created PVCs actually carry.
