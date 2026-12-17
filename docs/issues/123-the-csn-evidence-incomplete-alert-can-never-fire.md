---
id: 123
title: "SlaptainCSNEvidenceIncomplete can never fire: it selects an Unknown condition by value 0"
state: open
labels: [kind::bug, area::monitoring]
created: 2026-12-17
source: "review of the #122 plan, 2026-12-17"
---

# #123 SlaptainCSNEvidenceIncomplete can never fire

**Read from the code** (not measured on a live stack):

- The rule (`monitoring/prometheus-rules.yaml`) is
  `slaptain_cluster_condition{condition="ReplicationConverged",reason="CSNQueriesIncomplete"} == 0`.
- The operator sets that reason only with status `Unknown`
  (`operator/internal/controller/csn_convergence.go`, the unreadable-pairs arm).
- kube-state-metrics maps a condition to 1 for `True` and 0 for `False`;
  `Unknown` is absent, never 0 — stated in the metric's own help text
  (`monitoring/kube-state-metrics-values.yaml`) and decided in ADR-033
  decision 5.

So the series the rule compares with 0 does not exist when the condition
carries that reason, and the alert cannot fire. `monitoring/prometheus-rules-test.yaml`
has no case for it, which is why nothing noticed. Every other rule that selects
a reason with `== 0` selects a `False` reason (`CSNsDiverged`, `GlueSuffix`,
`DataMissingOnPods`, `DataMissingOnReadOnlyPods`) and works.

**Proposed:** express "some (pod, database) pair unreadable" from Surface 2,
which measures it directly — pairs read fewer than pairs expected, with pairs
expected above zero — rather than through a condition whose `Unknown` the
condition metric cannot carry. Keep `for: 10m`. Check the interplay with
`SlaptainCSNEvidenceNone` (pairs read zero), so a total loss does not raise
both.

**Done when:** a `promtool test rules` case goes red against today's rule
(the input series an incomplete read produces, alert expected, none fires),
then green against the new expression; and a case shows a complete read
raises nothing.
