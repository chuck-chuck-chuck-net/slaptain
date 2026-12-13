---
id: 108
title: "Four disagreements between ADRs, or between an ADR and itself, that nobody has settled"
state: open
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
