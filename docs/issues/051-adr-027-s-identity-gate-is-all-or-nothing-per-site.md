---
id: 51
title: "ADR-027's identity gate is all-or-nothing per site"
state: open
labels: []
created: 2026-09-16
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #51 ADR-027's identity gate is all-or-nothing per site

**What:** `slapddatabase_controller.go:302-320` withholds syncrepl configuration
while *any* RW pod is missing its node-local identity entry. The invariant is
sound — point a consumer at a provider lacking the entry and the bind DN does
not resolve there, so it fails with `err=49` forever — but the scope is wider
than the invariant needs.

**What it cost, measured:** one wedged pod (unable to answer the identity probe)
withheld **every stanza for every database on every pod at that site**, for the
whole 874 s freeze. The site therefore never repointed its external stanzas at a
peer's new pod IPs, and the e2e cross-site recovery spec failed at its 480 s
budget. The freeze was the cause; the gate's scope is what turned one sick pod
into a site-wide replication stall.

**Wanted:** withhold only the stanzas that *name* an unconverged pod. A stanza
pointing at a healthy provider is not made unsafe by a third pod's missing
entry. That preserves the ordering guarantee the cutover rests on while
removing the amplification.

**Note it is a guard narrowing, not a bug fix:** the gate does what ADR-027 says
it should. Changing it needs an ADR-027 amendment recording why the narrower
scope still satisfies the cutover's ordering property, and what an operator
should see instead (today the withholding is an INFO line and nothing surfaces
on the CR — arguably the worse half of this entry).

---
