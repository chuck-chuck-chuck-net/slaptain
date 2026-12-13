---
id: 90
title: "The default session-log source names a journal that does not exist"
state: closed
closed: 2026-12-10
resolution: "CLOSED (2026-12-10, ADR-056)"
labels: []
created: 2026-12-02
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #90 The default session-log source names a journal that does not exist

*Closed by ADR-056.* The init container takes the source from the data
database's own `olcAccessLogDB`, so a database without a journal gets no
source, and `StartupConfigConverged` is gone. A `deltaSync: false` database
keeps any `olcSpSessionlog` an older operator wrote (live and harmless). The
original entry follows as the record.


Unset `spec.replication.syncprovSessionlogSource` resolves to `Accesslog`
(`3328355`), and `desiredSessionlog` checks neither `deltaSync` nor
`replication.enabled`. A database without delta-syncrepl has no
`cn=accesslog-<db>`, yet `<cluster>-startup-config` declares it as the source.

Observed 2026-12-02 on the e2e-migration fixture: the `deltaSync: false`
`fakeprod-db` reports `StartupConfigConverged=False/RestartRequired` (live
`<absent>`, declared `cn=accesslog-fakeprod-db`).

- **Not dangerous at startup:** the init container refuses the value ("names
  no configured database", `startup_config.py` R4) and slapd starts with the
  configuration it had. `planSessionlog` keeps the in-memory log, because the
  replacement never arrives.
- **But a false condition that no restart can clear.** It tells the operator
  of a plain-syncrepl database to restart a pod for a change that cannot land.
- **The CRD documentation contradicts the code.** It still calls `InMemory`
  the default and "what an unset field means".
- **Unchecked:**
  - whether a non-replicated database is affected the same way;
  - whether the consumer-only `slaptain-db`'s `NoReachablePod` for overlays
    it does not have (`StartupConfigConverged`, `AccesslogPurgeConverged`) is
    the same family.

Likely fix: the unset default resolves to `Accesslog` only where a journal
exists (replicated, delta), otherwise to `InMemory` — decided in
`desiredSessionlog`, so the startup table and the live half cannot disagree.
Needs the root-cause pass first.

---
