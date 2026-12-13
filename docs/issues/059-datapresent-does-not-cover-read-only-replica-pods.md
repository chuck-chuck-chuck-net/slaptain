---
id: 59
title: "`DataPresent` does not cover read-only replica pods"
state: closed
closed: 2026-09-14
resolution: "DONE (2026-09-14)"
labels: []
created: 2026-09-14
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #59 `DataPresent` does not cover read-only replica pods

The probe now visits the `<name>-readonly-N` pods too, so an RO-only glue
(ADR-025 evidence item 5: a consumer initial-syncing from a glued provider
replicates the glue with the same entryUUID) is visible to the standing signal
and not only to `slctl inspect`. The deferred call — that including RO pods
widens the transient False window during a legitimate initial sync — was
answered by a distinct reason rather than by suppression:
`False/DataMissingOnReadOnlyPods` when every writable pod has the entry and a
read-only one does not, so an alert rule can hold it to a longer fuse than
`DataMissingOnPods` / `GlueSuffix`. Phase-neutral (the `readOnlyReadyReplicas`
precedent), observability-only (ADR-012), and byte-identical behaviour at
`readReplicas: 0`. See the ADR-025 amendment of the same date.

---
