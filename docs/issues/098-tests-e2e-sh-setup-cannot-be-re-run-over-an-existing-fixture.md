---
id: 98
title: "`tests/e2e.sh setup` cannot be re-run over an existing fixture"
state: open
labels: []
created: 2026-12-07
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #98 `tests/e2e.sh setup` cannot be re-run over an existing fixture

A second `./tests/e2e.sh setup` against a site that already carries the fixture fails at the
mesh chart's `helm upgrade` with a server-side-apply conflict:
`conflict with "manager" … .spec.replication.accesslogPurge.retention` on SlapdDatabase
`example-db`. When the SlapdDatabase controller adds its finalizer it writes the whole object
back (`r.Update(ctx, sd)`, `slapddatabase_controller.go:133`). The round trip through the typed
struct re-serialises `retention: "48h"` as `"48h0m0s"` — a `metav1.Duration` — so the field
changes value and field manager `manager` takes ownership of it; the next apply of the chart's
`48h` conflicts. Observed live (the stored CR read `{"retention":"48h0m0s"}`) on a single site,
2026-12-07; the workaround is `teardown` before `setup`.

Two things are wrong, and a fix needs to decide which to fix: the finalizer is added with a full
`Update` where a patch of `metadata.finalizers` would touch nothing else, and a Duration-typed
field does not round-trip its user's spelling. The first is the narrow fix and also stops the
operator from owning user fields at all; red first with a spec that re-applies the chart.
Predates ADR-053.
