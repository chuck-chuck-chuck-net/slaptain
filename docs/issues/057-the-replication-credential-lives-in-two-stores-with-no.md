---
id: 57
title: "The replication credential lives in two stores with no reconciliation between them"
state: closed
closed: 2026-09-15
resolution: "DONE (2026-09-15, ADR-027)"
labels: []
created: 2026-09-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #57 The replication credential lives in two stores with no reconciliation between them

**What:** `cn=replication,<suffix>`'s password exists as (a) a per-site k8s
Secret (`<dbname>-credentials`, create-only, ADR-008) and (b) a `userPassword`
on an entry INSIDE the replicated DIT. The DIT converges mesh-wide on its own
(CSN conflict resolution picks winners); the Secrets don't, and nothing detects
or repairs the skew: `ensureReplicationUser` is create-if-missing on the entry's
existence — it never verifies or converges the password, so a stale, foreign, or
even **passwordless** entry (observed live 2026-09-13: an ACL-stripped copy with
no `userPassword` at all — a state that locks every consumer out and satisfies
the existence check forever) is permanent until the DIT is wiped.

**Consequences, all currently by-design-unsupported rather than handled:**
rotation of `replication-password` breaks the mesh silently; re-running
`tests/e2e.sh setup` over retained DITs rotates the Secrets but not the entries
(same class — the supported reset is a full teardown including PVCs); and a
mesh that ever ran with divergent Secrets (the 2026-09-13 db2 breakage) cannot
self-heal because the repair channel is the broken channel.

**Why deferred:** a converge-the-password path is its own design pass —
multi-master needs a single-writer rule (every site rewriting the entry to its
own Secret is a churn storm; the passwords must already be uniform per
ADR-008), a bind-probe as the drift detector, and decided rotation semantics.
ADR-008 explicitly says create-only/never-rotates today; changing that is an
ADR amendment, not a bug fix.

**How, when picked up:** detect first (a per-database self-bind as
`cn=replication,<suffix>` from the operator; surface a condition on
SlapdDatabase when it fails — cheap, no writes, catches all of the above
loudly), and only then decide whether/where a repair write belongs.

## 2026-09-14: the detector now has a pattern to copy, and a rule to obey

Two things landed today that make the "detect first" half cheaper and better
defined than when this was written:

- **The pattern exists.** `internal/suffixprobe` is a shared per-pod LDAP probe
  consumed by the operator (`DataPresent`), the backup controller
  (`SourceSuffixHealthy`) and `slctl` — one classifier, three call sites, no
  duplicated predicate. A replication-credential probe is the same shape: bind
  as `cn=replication,<suffix>` per database per pod, surface a condition, write
  nothing. Copy that structure rather than inventing a fourth.
- **ADR-026 constrains the repair half.** R2: a destructive or corrective action
  on state the operator does not exclusively own may not be authorised by
  evidence it does not own. The `cn=replication` entry is *mesh-shared* state
  whose competing writers include every other site and any human with
  `ldapmodify`, so a repair write needs an explicit single-writer rule — which
  site, which pod, on what authority — before it can be safe. That is precisely
  the design pass this item defers, and R2 is now the frame for it: report and
  stall is the cheap correct default; repairing needs ownership.

---

## 2026-09-15: closed by removing the store, not by reconciling the two

ADR-027 moved the replication identity to `cn=repl-<db>,cn=slaptain-auth` in a
per-pod, never-replicated auth database on the data PVC, converged from the
Secret on every reconcile. That kills this item at its cause rather than
answering it: the duplication is inherent to simple bind, but the verifier copy
is no longer in the *replicated customer tree*, so it is no longer shared
multi-writer state — no single-writer rule is needed, no drift detector, and
rotation is supported (measured 52 s across four pods; worst case is the
SlapdDatabase resync floor of 5 minutes).

The "detect first" plan was therefore overtaken, not executed. The two live
findings that motivated this entry — the 19-day dead db2 link and the
password-stripped copy — are both impossible in the new store: it is node-local,
so nothing replicates a foreign or ACL-mangled copy into it, and the entry is
converged rather than create-if-missing.

**What remains, and it is not this item:** the legacy `cn=replication,<suffix>`
entry and its grants are deliberately retained for the staged-upgrade window
(ADR-027 migration steps 2+3). Dropping the grants is step 4, a separate
release; deleting the entry itself is a documented manual cleanup, because it is
a write into replicated state the operator does not own (ADR-026 R2). Two
window caveats are recorded in CLAUDE.md and ADR-027: the migration window is
one-directional (a NEW consumer against an OLD provider fails — pin
`externalPeers[].bindDN` meanwhile), and rotating the Secret mid-window strands
the create-only legacy entry.
That second caveat has a security half that was its own item — see
"Rotating `replication-password` does not revoke the leaked credential", closed
by step 4 on 2026-12-01.

---
