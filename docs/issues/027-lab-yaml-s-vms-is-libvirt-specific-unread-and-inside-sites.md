---
id: 27
title: "`lab.yaml`'s `vms:` is libvirt-specific, unread, and inside `sites[]`"
state: open
labels: []
created: 2026-09-21
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #27 `lab.yaml`'s `vms:` is libvirt-specific, unread, and inside `sites[]`

`lab.yaml` began as a description of one lab for `tests/e2e.sh` and is now the
input to four user-facing bootstrap scripts. `sites[].vms` did not make that
transition well: it names libvirt domains and `qemu+ssh://` hypervisor URIs, it
is **read by nothing today** (`grep` finds no consumer — it is documented as
"planned: ITS#9580 dormancy repro"), and it sits inline in `sites[]` next to the
fields every user must fill in. A stranger reading the sample cannot tell that
four fields are required and the fifth is an unimplemented convenience for one
hypervisor.

Verified, so the awkwardness is cosmetic rather than functional: a `lab.yaml`
carrying only `sites[].{name,serverIDIndex,context,endpoint}` — no `vms`, no
`nodeAccessIP`, no `slaptain:` section — works with all four `scripts/mesh-*.sh`
and with `e2e.sh config`. Nothing requires the field.

Options, in the order they appeal:

1. **Drop it until the repro needs it.** It describes a test that has not been
   written. Re-adding it costs one commit, and the format stops promising
   something nothing reads.
2. **Nest it under a clearly-optional, clearly-scoped key** — `disruption:` or
   `platform: {libvirt: …}` — so the file separates "facts the bootstrap needs"
   from "facts only outage testing needs, on one hypervisor".
3. Leave it and document the split in the sample's comments. Cheapest, and the
   one that leaves a reader guessing which fields matter.

Whatever is chosen, the underlying rule is worth stating in the sample: this
file has two kinds of content, and only one of them is required to stand a mesh
up.

---
