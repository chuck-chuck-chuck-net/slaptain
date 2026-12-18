---
id: 100
title: "slapd 2.7.2 can segfault when its stanzas are rewritten during bring-up, and then advertises a `contextCSN` no entry carries"
state: open
labels: []
created: 2026-12-08
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #100 slapd 2.7.2 can segfault when its stanzas are rewritten during bring-up, and then advertises a `contextCSN` no entry carries

Seen twice in the CI smoke tier (runs 47783453015 attempt 1 and 47897105369, 2026-12-07) as a
`replication-converged` failure: `ReplicationConverged=False (CSNsDiverged)` for
`dc=second,dc=example,dc=net` (1.7 s and 1.3 s lag) for the full 180 s. The images were ruled
out first: the slapd images before and after ADR-054's library change have byte-identical
merged filesystems.

**What happened**, from the runs' kind node logs and operator logs:

1. During bring-up the operator created `example-db2` on `slapd-2`, seeded it on `slapd-0`
   (sid 001), then logged `replacing syncrepl stanzas` on `slapd-2`. About one second later
   **slapd on `slapd-2` exited with SIGSEGV** (containerd `exit_status:139`, 08:49:22.989 and
   19:02:51.999); the operator's next call got `connection reset by peer`, then
   `connection refused`. A third exit 139, on `slapd-0` later in the first run, is unanalysed.
2. The restarted slapd generated a fresh `contextCSN` with its own sid 003, 41 ms after start
   in both runs — `syncprov_db_open` on a suffix with no stored `contextCSN`
   (`syncprov.c:4106-4145`, logged as `generated a new ctxcsn`): the data checkpoint (`100 10`,
   ADR-045) had not been reached and an unclean stop skips the one on close. This is the
   regeneration ahead of content ADR-045 measured, which nothing repairs on back-mdb.
3. That CSN belongs to no write and is in no journal, so delta-syncrepl never carries it, and
   the pods disagree until a write to the database or a pod rebuild. The spec's randomised
   order decides only whether such a write comes first and hides it.

Control: a clean SIGTERM restart of `slapd-2` (checkpoint on close) logged no
`generated a new ctxcsn` and the cluster stayed converged. Ten fresh single-site lab setups with the
spec run first never crashed (0 slapd restarts recorded), so the crash is rare or depends on
the CI environment (kind on a GitHub runner).

**Not established: the crash site.** The crashed container's log was gone before the dump.
It resembles the 2.7.1 crash recorded below under deleting and re-creating a replicated
database (a crash milliseconds after an `olcSyncRepl` + `olcMultiProvider` MOD), but this
setup had no earlier delete. Inherited behaviour (ADR-052): the segfault is slapd's, and so is
the regeneration.

**What is in place** (user-facing: `docs/SLAPD-BEHAVIOUR.md`, "slapd 2.7.2 can crash while its
replication configuration is changed" and the `contextCSN` section after it):

- The `replication-converged` spec captures per-pod CSN evidence when it fails, including each
  pod's slapd restart count and the crashed container's log (`slapd.previous.log`), into the
  directory CI uploads.
- The e2e suite fails as soon as any slapd container has restarted, naming the pod and saving
  the crashed container's log, so a crash is reported as a crash and not minutes later as a CSN
  divergence.

**Observing it.** Every CI smoke run (a pull request labelled `dev images`) now reports a slapd
crash as its own failure, with the crash log. Record each occurrence here: date, run, image
flavour, pod, what the operator wrote to that pod in the preceding seconds.

| date | run | image | pod | preceding operator write |
|---|---|---|---|---|
| 2026-12-17 | three-site lab mesh, full suite with the gated tiers, `cleanup-policy` spec | `2.7.2-0+pure1` | `slapd-2` | `cleanup-del-db` added (23:48:32.394), its syncprov and accesslog overlays, then `olcSyncRepl` + `olcMultiProvider` at .550; crash after .570 |
| 2026-12-07 | 47783453015 attempt 1 | 2.7.2 pure | slapd-2 | `replacing syncrepl stanzas` (example-db2, bring-up) |
| 2026-12-07 | 47783453015 attempt 1 | 2.7.2 pure | slapd-0 | unanalysed (09:02, later specs) |
| 2026-12-07 | 47897105369 | 2.7.2 pure | slapd-2 | `replacing syncrepl stanzas` (example-db2, bring-up) |
| 2026-12-11 | lab mesh cycle (scaleup spec) | 2.7.2 pure | slapd-scaleup-0 | the operator's pod restart for the session log source (ADR-056 decision 8) on the standalone-to-HA flip; the log ends right after a replication bind and persistent search; two restarts. **Explained:** the uninitialised-pointer crash on a journal without `minCSN` (entry below; reproduced 4/4 on 2.7.2, 5/5 on `-ol26`). The operator no longer restarts pods for the session log (ADR-056 decision 8) |

Check for each other occurrence above whether the crashed container's log ends in a
persistent search with a sync cookie on a journal (`cn=accesslog-<database>`):
that is the signature of the uninitialised-pointer crash on a journal without
`minCSN` (entry below).

**Research, when there is time and CI capacity** (each item costs CI runs, so it waits):

1. *A rate.* Add a label-filter input to the e2e workflow's manual trigger, then run the
   `replication-converged` spec straight after setup about ten times. With the restart check
   in place a pass also says whether slapd crashed, so passes count.
2. *2.6 or 2.7.* The same runs on the `-ol26` pair (the selector's `lmdb0.9` cells on a fresh
   fixture). Only 2.7.2 has been seen crashing.
3. *A backtrace.* Run the 2.7 arm on the `-debug` slapd variant (`docs/DEBUG-IMAGES.md`), so the
   next crash names its site; the ASan variant if it looks like memory corruption.
4. *Upstream.* With a crash site, decide whether it is a known ITS or a new report (the
   maintainer files upstream reports). Compare with the 2.7.1 crash recorded under deleting and
   re-creating a replicated database, which also followed an `olcSyncRepl` modify.
5. *Optionally* let `ReplicationConverged` name the case it can see — a serverID in one pod's
   `contextCSN` that no entry carries — instead of a plain `CSNsDiverged`.

Raising the timeout, writing to the database inside the spec, or pinning the spec order would
each hide the case and are not fixes.

**2026-12-17, the crashed container's log kept.** The first occurrence with
`slapd.previous.log`. That process had deleted no database; it had added four
in the 90 s it ran. In the ~20 ms between the stanza MOD and the last logged
line: the database's first seed entry arrived by syncrepl; two peers bound as
`cn=repl-cleanup-del-db` and registered persistent searches on
`cn=accesslog-cleanup-del-db`; the data database's syncprov checkpoint
(`rid=062`) ran twice, the second time as the last line. The restarted slapd
logged `generated a new ctxcsn` with its own sid (`003`) 51 ms after start, as
in the CI runs; the spec deletes the database, so the divergence did not
outlive it. Still no stack: the build carries no debug symbols. The window is
narrower than "about a second", and it is a fresh process, which rules out a
reference kept from an earlier delete (#32's reasoned cause) for this
occurrence.
