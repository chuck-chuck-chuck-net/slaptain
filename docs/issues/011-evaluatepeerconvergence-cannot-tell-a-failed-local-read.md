---
id: 11
title: "`evaluatePeerConvergence` cannot tell a failed local read from an empty database"
state: open
labels: []
created: 2026-10-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #11 `evaluatePeerConvergence` cannot tell a failed local read from an empty database

`csnReading.Answered` is true whenever `Err` is empty
(`csn_convergence.go:45-52`), so a database **read fine and genuinely empty** is
distinguishable from one whose read **failed**. But `localVerdict`
(`csn_convergence.go:56-66`) carries only `NewestBySuffix`, and both collapse to
an absent key.

The 2026-10-06 fix therefore treats them alike, which is safe but coarse, and has
two costs:

1. A never-written database makes every external peer read `PartiallyVerified`
   for as long as it stays empty — on a healthy cluster. The kind of standing
   warning that trains people to ignore the field.
2. **A third false-`Synced` survives, and it is the most reachable of the
   family.** A local database that is empty-but-readable while the peer HAS data
   still reports `Synced`, via the same clamp: we hold no baseline, so the
   remote's CSN looks ahead, and the clamp zeroes the deficit. That is every new
   site's initial-sync window — the peer holds entries we do not, and the verdict
   says in sync. No failure required, just a fresh site joining a mesh.

**The three-way rule:**

| local | remote | verdict |
|---|---|---|
| read FAILED | anything | unverified (what the 2026-10-06 fix does for all of these) |
| answered, EMPTY | empty | `Synced` — both agree there is nothing |
| answered, EMPTY | has data | `Lagging` — we are missing what the peer has |
| answered, has data | empty | `Lagging` (unchanged) |

Cost: a field on `localVerdict`, a signature change on
`evaluatePeerConvergence`, and one case in the red commit `01f8091` would have to
change — it expects `PartiallyVerified` where the refined rule says `Synced`.
Deferred deliberately rather than rewriting a committed red.

---


---
