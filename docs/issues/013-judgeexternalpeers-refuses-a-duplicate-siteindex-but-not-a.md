---
id: 13
title: "`judgeExternalPeers` refuses a duplicate `siteIndex` but not a duplicate peer `name`"
state: open
labels: []
created: 2026-10-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #13 `judgeExternalPeers` refuses a duplicate `siteIndex` but not a duplicate peer `name`

`ExternalPeers` carries no `+listMapKey=name`, so the API server will not reject
two peers sharing a name, and `judgeExternalPeers` checks `siteIndex` only. A
duplicate name is therefore an accepted spec.

It is not harmless. Anything that joins spec to status **by name** gets a
non-injective map: measured during the ADR-033 Surface 2 review, two peers named
`dup` with 3 and 0 discovered providers produced a reading where the peer with
three reported **zero**. That is a *wrong* value rather than a missing one, which
is the one failure mode a monitoring surface has no way to look suspicious while
committing.

Surface 2 now joins by index, which is reliable because the status list is
rebuilt from the same spec slice in the same order every pass, and
`TestClusterObservationJoinsPeersByIndexNotByName` pins it. But the join is only
one consumer: the defect is that the spec admits the state at all.

**Fix shape:** refuse a duplicate `name` the way a duplicate `siteIndex` is
already refused — same place, same shape of message. A `+listMapKey=name` marker
on the field would additionally let the API server reject it, which is better
still, but it is a CRD change and wants its own blast-radius pass (it also makes
the list a merge key for server-side apply, which this operator uses).

**Consequence worth stating:** once refused, the Surface 2 fixture becomes
unconstructible from a real spec, and those tests turn into the record of *why*
the join is index-keyed rather than coverage of a reachable state. They stay
correct either way — the fixture builds the spec directly rather than through
validation — so tightening validation cannot rot them.

**Found 2026-10-06** during the Surface 2 correctness review, reported rather
than taken: it is a validation change with its own blast radius, not part of a
metrics milestone.

---
