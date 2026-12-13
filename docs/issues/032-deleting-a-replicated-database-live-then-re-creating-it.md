---
id: 32
title: "Deleting a replicated database live, then re-creating it, crashes slapd 2.7.1"
state: open
labels: []
created: 2026-10-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #32 Deleting a replicated database live, then re-creating it, crashes slapd 2.7.1

Measured 2026-10-08 on the 2.7.1 build slaptain ships (`0.3.0` images). If a slapd
process deletes a replicated database from `cn=config` while it is running, and that
same process later re-creates a database with the same suffix, the process can crash.
This is what `cleanupPolicy: Delete` followed by re-adding the SlapdDatabase does, and
the cleanup-policy e2e does exactly that.

**Demonstrated**

- *Local reproduction, two slapd processes in one container.* The provider holds the
  suffix with syncprov plus accesslog. Each iteration on the consumer, all through
  `cn=config` over LDAP:
  1. ADD the data mdb database, then ADD the accesslog mdb database.
  2. ADD syncprov on the log DB, then syncprov and accesslog on the data DB.
  3. MOD `olcSyncRepl` (three delta-syncrepl stanzas: one valid provider, one with a
     wrong password, one to a closed port) together with `olcMultiProvider: TRUE`.
  4. Wait 0.05–0.5 s, then replace the stanza set.
  5. Delete deepest-first: the data DB's overlays, the data DB, the log DB's overlay,
     the log DB.

  Same suffix every iteration, fresh directories each time. Result: **7 crashes in 7
  runs, with or without a monitor database**. Every crash came at iteration 2–6 and
  never at iteration 1; a delete earlier in the same process is needed.
- *Two crash signatures, both seen in both arms:*
  - SIGABRT (exit 134): `back-mdb/id2entry.c:828: mdb_opinfo_get: Assertion '!rc'`,
    reached via `mdb_entry_get` ← `overlay_entry_get_ov` ← `fe_acl_attribute` ←
    `backend_attribute`.
  - SIGSEGV (exit 139): a call through a NULL or garbage pointer under
    `mdb_cursor_open` ← `mdb_dn2id` ← `mdb_dn2entry` ← `mdb_entry_get` ←
    `overlay_entry_get_ov` ← syncprov or accesslog.

  No back-monitor frame appeared on any crashing thread.
- *Variants that did not crash:*
  - 0 crashes in 50 iterations of a fresh process re-creating the databases on the
    leftover LMDB files, with no delete in that process.
  - 0 crashes in 120 iterations of the same with two live peers consuming from the
    re-created databases.
  - 0 crashes in 1,200 live `olcSyncRepl` replacements with peers attached.

  Each count spans both arms, monitor database present and absent.
- *Reproduced through the operator* on a throwaway three-replica cluster, three rounds
  of {add a SlapdDatabase with `cleanupPolicy: Delete`, delete it, scale 3→2→3}. One
  pod exited 139 during the round-2 re-add. That process had deleted the same database
  in round 1. It died about 10 ms after the `olcSyncRepl` + `olcMultiProvider` MOD on
  the re-created data database, which sat at the same `{N}` positions the deleted one
  had used.

**Inferred, not reproduced**

A fixture pod crashed (exit 139) during the cleanup-policy spec the same day. Its
process had issued no delete; it was re-creating a database on leftover state from an
earlier run (old CSNs applied, peers answering "consumer has state info but provider
doesn't"). Treated as the same class by inference only.

**Reasoned, not proven**

The stacks point at a dead LMDB environment or transaction, reached through a
reference that outlived the deleted database: the accesslog overlay's log-DB pointer,
syncprov's per-database state, or syncrepl's write backend. Our build ships no debug
symbols (the vendored packaging produces no dbgsym packages), so the backtraces stop
at exported symbols.

**Upstream:** ITS#10607 (a cn=config use-after-free under *concurrent*
modify/modrdn/delete, fixed after 2.7.1) was checked and does not match: every
crashing sequence here was sequential on one connection, and that ITS leaves ADD
unaffected. No ITS for this class was found.

**Coverage gap:** the cleanup-policy e2e passed while the pod crashed underneath it,
because it never looks at `restartCount`. A spec that deletes databases on live pods
should fail when a slapd restarts during it.

*Candidate mitigation, needs its own design:* do not re-create a suffix in a slapd
process that deleted a database earlier, without a pod restart in between. That is in
the spirit of ADR-019's "never reuse an olcDatabase={N} DN across a delete". Whether it
is enough, and what it costs in rolls (ADR-013), is open.
