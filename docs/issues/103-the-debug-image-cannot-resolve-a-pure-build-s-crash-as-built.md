---
id: 103
title: "The `-debug` image cannot resolve a pure build's crash as built"
state: open
labels: []
created: 2026-12-12
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #103 The `-debug` image cannot resolve a pure build's crash as built

Two fixes in the image build, both with a working manual route in
`docs/DEBUG-IMAGES.md` ("Known limitations"):

- `slapd-debug` in `docker-bake.hcl` sets no `SLAPTAIN_PATCHES`, so it builds
  the patched flavour while the unsuffixed release is pure (ADR-040). Default it
  to pure, or offer both flavours.
- The runtime stage of `images/openldap/Containerfile` copies
  `/usr/lib/debug/.build-id` but not `/usr/lib/debug/.dwz/`, which the `.debug`
  files reference through `.gnu_debugaltlink`; gdb stops with
  `could not find supplementary DWARF file`. Copy `.dwz` too.
