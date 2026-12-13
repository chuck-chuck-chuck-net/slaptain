---
id: 25
title: "A discovery refusal is invisible outside the operator log"
state: open
labels: []
created: 2026-10-05
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #25 A discovery refusal is invisible outside the operator log

`reconcileExternalPeerStatuses` writes a discovery error into
`status.lastError`, and `checkPeerCSNConvergence` then runs for the same peer
and unconditionally overwrites it with its own verdict — which, for a peer with
no addresses, is the generic `no remote addresses available`. The message naming
the offending pod survives only in the operator log.

Pre-existing mechanism; ADR-031 M1 is what gives it a message worth preserving,
since its done-criterion is "a malformed pod name refuses that peer **with the
pod named**" and `kubectl get sc -o yaml` does not name it.

**Fix:** do not clobber a non-empty `status.lastError` with the generic
no-addresses verdict, or give discovery its own field the CSN pass does not own.
Found 2026-10-05 by the M1 correctness review.

**This is also what blocks a finer diagnosis downstream.** ADR-031 M4b reports
every discovery failure as one reason, `PeerProvidersUndiscovered`, because
discovery publishes all five causes — first bringup, a bad kubeconfig, remote
RBAC, an unparseable remote pod name, a duplicate remote ordinal — identically,
as an empty provider list. Separating them cannot be done downstream; it has to
be carried out of discovery, which is this entry.

---
