---
id: 19
title: "`tests/e2e.sh setup` never re-applies CRDs, so a new API field is silently dropped"
state: open
labels: []
created: 2026-10-15
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #19 `tests/e2e.sh setup` never re-applies CRDs, so a new API field is silently dropped

`e2e.sh setup` installs the operator chart with Helm, and Helm applies a
chart's `crds/` **only on the first `install`, never on an `upgrade`** — the
trap CLAUDE.md already documents for `make operator-helm-install`, which is why
that target depends on `operator-crd-apply`. `e2e.sh` has no such dependency.

So a lab cluster that has ever had the operator installed keeps the CRD it was
first given. A newly added spec field is then **pruned by the API server**: the
`kubectl apply` succeeds, prints `Warning: unknown field`, and the object lands
without it. Every downstream assertion reads as "the feature does nothing"
rather than "the field never arrived", which is a long way from the cause.

Found while landing ADR-034 (2026-10-15): the `syncprovSessionlogSource` field
did not reach a single-site lab cluster through `e2e.sh setup`, and the run only moved after a manual
`make operator-crd-apply CONTEXT=<context>`.

Fix: `e2e.sh setup` applies the CRDs the way the Makefile does, server-side,
before the chart. Cheap, and it removes a failure mode whose symptom points
nowhere near its cause. It closes this install path only — the detection
question is the entry above.
