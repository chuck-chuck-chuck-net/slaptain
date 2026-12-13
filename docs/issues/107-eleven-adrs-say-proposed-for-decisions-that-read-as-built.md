---
id: 107
title: "Eleven ADRs say Proposed (or validated less than they were) for decisions that read as built"
state: closed
closed: 2026-12-13
resolution: "Status lines updated with evidence; ADR-052 accepted by the maintainers; ADR-006 partly built (#112)"
labels: [kind::docs]
created: 2026-12-13
source: "the ADR decision blocks, 2026-12-13"
---

# #107 Eleven ADRs say Proposed (or validated less than they were) for decisions that read as built

When every ADR got its "Decision as it stands" block, the Status lines below
looked stale against the ADR's own text. They were reported, not changed: a
Status line moves on evidence that the decision is built and validated, not on
a reading.

- ADR-005, ADR-006, ADR-007, ADR-047, ADR-048, ADR-052, ADR-053, ADR-054,
  ADR-055: `Proposed`, while the text (or the code) records the decision built,
  measured or under test. ADR-055 records a single-site validation only.
- ADR-027: `Accepted (single-site; mixed-version mesh behaviour unvalidated)`,
  while its 2026-12-01 amendment records step 4 validated on a three-site mesh
  (122/1) and the migration scenario at 7/7.
- ADR-046: records nothing about being built; the publish-dev and cleanup-dev
  workflows exist.

Done when each Status line states what is built and how it was validated, with
the evidence named, and the decision block and the index line in `CLAUDE.md`
follow it.

## Progress (2026-12-13)

Updated with the evidence named in each Status line: ADR-005, ADR-007, ADR-027,
ADR-046, ADR-047, ADR-048, ADR-053, ADR-054 and ADR-055 (Accepted), ADR-006
(Proposed, partly built: #112). ADR-052, a policy record whose acceptance is the
maintainers' decision, was accepted the same day.

