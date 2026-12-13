---
id: 78
title: "A context the lab file does not describe can collide with a real site"
state: open
labels: []
created: 2026-10-19
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #78 A context the lab file does not describe can collide with a real site

`tests/e2e.sh`'s `assign_site_names` gives an undescribed context `site-<idx>`
by position. With a lab file present, `config <described-ctx> <undescribed-ctx>`
therefore names the second one `site-2` at index 1 — which collides with the
lab's own `site-2` if it has one. Two sites, one name, one serverID slot.

Pre-existing, found while fixing the adjacent topology disagreement, and **now
at least visible** in the `config` dump rather than silent — which is why it is
recorded here rather than fixed in passing.

## Shape of a fix (not written)

- Refuse a context the lab file does not describe when a lab file is in use, or
  assign it a name provably outside the lab's own set.
- Red first: `config` over one described and one undescribed context, asserted
  to produce two distinct site names and two distinct `serverIDIndex` values.
