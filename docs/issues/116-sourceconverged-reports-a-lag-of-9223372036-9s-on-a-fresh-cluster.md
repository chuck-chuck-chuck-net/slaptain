---
id: 116
title: "SourceConverged reports a lag of 9223372036.9s on a fresh cluster"
state: open
labels: [kind::bug, area::operator]
created: 2026-12-15
source: "#109 real-platform runs, 2026-12-15"
---

# #116 SourceConverged reports a lag of 9223372036.9s on a fresh cluster

Observed on a freshly created two-pod cluster, on the first backup a minute
after its database was seeded:

    SlapdCluster slapd reported ReplicationConverged=False (CSNsDiverged) ...:
    CSN divergence on 1 of 1 databases across 2 pods: dc=example,dc=org (9223372036.9s lag)

9223372036.9 s is the largest `time.Duration` (max int64 nanoseconds). A
sentinel, most likely for "a pod has no CSN for this serverID yet", reaches the
message as a duration. The verdict itself (diverged) may well be right for a
pod that has not received anything yet; the number is not.

Not root-caused: find where the cluster's convergence check computes the lag,
and what it does when one side has no CSN for a serverID.

Done: the message names the absent CSN in words instead of a number, with a
unit test on that case, and the verdict for it stated (ADR-008: unreadable or
absent evidence is never a good verdict).
