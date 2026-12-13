---
id: 23
title: "`ExternalPeer`'s \"exactly one of uri, podAddresses, or discovery\" is unenforced"
state: open
labels: []
created: 2026-10-05
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #23 `ExternalPeer`'s "exactly one of uri, podAddresses, or discovery" is unenforced

`slapdcluster_types.go:364` documents the invariant in a comment and no CEL
rule implements it, so a peer with none of the three is admitted and fails at
reconcile instead. ADR-031 M4b makes that failure legible (`PeerAddressesEmpty`
withholds and names the peer), which is the important half — but admission is
where it belongs, and the comment currently claims a rule that does not exist.

**Fix:** an `XValidation` on the `ExternalPeer` type — per item, so it costs
nothing against the CEL budget that an unbounded list rule blew earlier.
Red-first: a peer with no mode is refused at `Create`.

Found 2026-10-05 by the M4b test author, checking whether its third refusal
reason was reachable from an admitted CR. It is.

---
