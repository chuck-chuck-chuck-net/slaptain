---
id: 102
title: "slapd's syncprov frees an uninitialised pointer when a journal has no `minCSN`"
state: open
labels: []
created: 2026-12-12
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #102 slapd's syncprov frees an uninitialised pointer when a journal has no `minCSN`

To report upstream, with the reproduction below. In the minCSN branch of
`syncprov_op_search` (`ad_minCSN && si_nopres && si_usehint`), `Entry *e` is
declared without a value (`syncprov.c:3459` in 2.7.2) and released when not NULL
(`:3503`). `overlay_entry_get_ov` sets it only on success, so when the journal's
root entry has no `minCSN` the release frees whatever the stack slot holds. The
same code is in 2.6.10 and 2.6.16. Initialising `e` to NULL is the fix.

The state: a journal with a `contextCSN` and no `minCSN`, i.e. a journal whose
database holds data the journal never logged. slapd generates the `contextCSN`
at startup; `minCSN` arrives with the first logged write. Restarted in that
state, the pod crashes at the first consumer that reconnects with a cookie, at
every start, until one write is logged. Routes into it:

- a standalone cluster switched to HA (journal attached to a populated
  database) — measured;
- a database added, or replication enabled, and the pod restarted before the
  first write — measured;
- a non-founder mesh site after its initial sync (data arrived by full
  refresh, not logged) — measured on a three-site mesh: two non-founder sites
  crashed when restarted after setup, exit 139 and exit 135, logs ending in a
  persistent search with a cookie on a journal; the 135 is consistent, no core;
- a pod rebuilt after losing its volumes (refills by refresh) — inferred;
- a restore (offline `slapadd`, nothing logged) — inferred.

The cure is any logged write, **a replicated one included**: within one
cluster, a write on pod-1 gave pod-0's journal `minCSN …#002#`, and pod-0's next
restart did not crash (measured). Across sites, measured on a three-site mesh:
one write at the first site gave every journal at every site a `minCSN` within
about 10 s, re-measured by every e2e setup. Measured on the pure 2.7.2 build (9 of 9 cores at that line) and on the
Debian 2.6.10 build `-ol26` ships (5 of 5 starts); plain upstream builds of both
held NULL in the slot and survived. Reproduced with two plain slapd processes,
no operator: a provider with a populated data database, the accesslog overlay
and its journal added, restarted; a delta-syncrepl consumer with a cookie
connects.

User-facing: `docs/SLAPD-BEHAVIOUR.md` and ADR-056 decision 8, whose runbook
restarts only after the first write. Whether the CI bring-up crashes above are
this defect is not established.
