---
id: 108
title: "Four disagreements between ADRs, or between an ADR and itself, that nobody has settled"
state: closed
closed: 2026-12-13
resolution: "all four settled from the code and the ADR text, no measurement needed; corrections appended to ADR-010, ADR-028, ADR-031, ADR-040; replicasPerPeer documentation fixed"
labels: [kind::docs]
created: 2026-12-13
source: "the ADR decision blocks, 2026-12-13"
---

# #108 Four disagreements between ADRs, or between an ADR and itself, that nobody has settled

Found while writing the decision blocks; each needs the code read (and where
the code cannot settle it, a measurement) before an ADR is amended.

1. **ADR-010, consumer-only.** The original Consequences say `olcMultiProvider`
   stays TRUE in both modes; the 2026-10-07 amendment says consumer-only writes
   `olcMultiProvider: FALSE`.
2. **ADR-031, the local site's index.** Decision 4 says the local site has no
   index and `serverIDBase` is unused; its Related section says
   "ADR-017 — `serverIDBase` supplies the local site index".
3. **ADR-040 against ADR-041, the volume-format preflight.** ADR-040's
   2026-10-23 amendment picks `slaptest` without `-u` and rejects reading the
   LMDB meta page; ADR-041 chooses the meta-page read and keeps `slaptest` in
   reserve. ADR-040 never mentions ADR-041.
4. **ADR-032 against `replicasPerPeer`.** ADR-031 refuses `replicasPerPeer >= 2`
   until ADR-032 lands; the operator documentation describes
   `spec.replication.replicasPerPeer` as buying cross-site link redundancy.

Done when each is settled from the code (or measured), the losing text gets an
amendment saying so, and the decision blocks agree.

## Resolution (2026-12-13)

All four settled from the code and the ADR text; nothing needed measuring.

1. ADR-010: the amendment is right. The operator writes
   `olcMultiProvider: FALSE` in consumer-only mode
   (`slapddatabase_controller.go`, `multiProvider = olcFalse` when
   `consumerOnly`). Correction appended to ADR-010.
2. ADR-031: decision 4 is right. An in-cluster RID is
   `layout.Local(segment, ordinal)`, with no site index (`ridstanza.go`); the
   Related entry is a leftover of the earlier draft. Correction appended.
3. ADR-040 against ADR-041: not a conflict. ADR-041 implements ADR-040
   decision 5 and rejects `slaptest` without `-u`, the proposal ADR-040's
   amendment had recorded. ADR-041 governs the instrument; ADR-040 gets a
   pointer. #110 is unblocked.
4. `replicasPerPeer`: the operator refuses any value above 1
   (`ridstanza.go`, `ReplicasPerPeerUnsupported`) and withholds the cluster's
   stanzas (ADR-031 decision 6). The documentation was the stale side, and it
   was a trap: both charts showed `replicasPerPeer: 2` as the example and the
   API field documentation promised link redundancy. Fixed in the field
   documentation (and so `kubectl explain`), both charts and the operator
   notes; ADR-028's 2026-09-28 amendment gets a correction.

