---
id: 56
title: "`slctl inspect`'s CSN check only ever looks at the FIRST data suffix"
state: closed
closed: 2026-09-14
resolution: "DONE (2026-09-14)"
labels: []
created: 2026-09-14
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #56 `slctl inspect`'s CSN check only ever looks at the FIRST data suffix

Fixed per database, mirroring the operator-side fix above: `inspect` probes
`contextCSN` for every non-`cn=` naming context, the verdict moved into a pure
seam (`cmd/slctl/cmd/csncheck.go`) keyed by suffix, and the cluster verdict is
the worst per-database one, naming the database it indicts. `--json` carries
`pods[].contextCSNBySuffix` (replacing the flat `contextCSN` array, which only
ever held the first suffix's vector) and the per-pod display gets one section
per database. The `dataSuffixFromNamingContexts` helper — the trap itself — is
deleted, and `debug-dump`'s identical first-suffix-only dump is fixed with it.
Also reworded the misleading "never synced?" on a pod with no contextCSN: a
hidden glue suffix entry takes `contextCSN` with it (ADR-025) and this probe is
anonymous, so the check no longer asserts a cause it cannot know. Unit
red-first, live-verified on a two-database cluster. The original entry follows
for its evidence.


**What:** `inspect.go` picks one suffix via `dataSuffixFromNamingContexts`
(first non-`cn=` naming context) and reads `contextCSN` for that one only. So
the `csn-convergence` check — and the per-pod `contextCSN` shown in the
detailed output — covers db1 and is blind to every other database on the
cluster. The two-database fixture has had no slctl CSN coverage for db2 since
it landed (2026-08-25).

**Why it matters:** same class as the operator-side defect fixed 2026-09-14
(a per-database quantity handled on a single-value axis), and slctl is the tool
a human reaches for when the operator's condition says something is wrong —
it currently cannot confirm or deny it for any database but the first.

**Why deferred:** found while fixing the operator half; folding it in would
blur a controller fix with a CLI change in a different binary, and the CLI
wants a decision of its own (per-suffix sections in the human output, a
`contextCSN` map in `--json`, and what `--short` prints).

**How:** probe every non-`cn=` naming context, key the check by suffix, and
report per-database (pass/fail naming the suffix). The ADR-025 suffix-health
probes in the same function already iterate all naming contexts — follow that
shape.

---
