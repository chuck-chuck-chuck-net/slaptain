---
id: 28
title: "The e2e fixture's founder is hardcoded `site-1`, and `e2e.sh config` claims it regardless"
state: open
labels: []
created: 2026-09-21
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #28 The e2e fixture's founder is hardcoded `site-1`, and `e2e.sh config` claims it regardless

`tests/resources/example/database{,2}.yaml` declare `seed.site: site-1`, so the
suite requires a site literally named `site-1`. Since `lab.yaml`'s
`sites[].name` became authoritative, a lab whose sites are named anything else —
`site-a`, `ams`, `fra`, the names the documentation itself suggests — renders a
mesh in which no site matches the declared founder.

The chart catches it, which is the good half: `slapd-mesh` refuses at render with
*"database … names seed.site … which is not a site in mesh.sites"*. Verified
against a two-site `site-a`/`site-b` lab file.

The bad half is that `e2e.sh config` prints the founder as a constant:

    site identities:      kube-a=site-a kube-b=site-b (founder: site-1, per spec.seed.site)

which names a site that does not exist in that lab, in the one command whose job
is to show you the resolved configuration before you run anything.

Two candidate fixes, and the choice is a real one:

- **Validate and refuse early.** `e2e.sh` checks that every founder named by the
  fixtures exists among the site names, and dies naming both. Honest, no hidden
  rewriting, and it makes the constraint explicit — but it means the suite only
  runs on labs whose sites are named `site-1..N`.
- **Substitute when building the directory values.** The suite already
  transforms the fixture CRs into chart values; it could map the declared
  founder onto the first site's actual name. More flexible, at the cost of the
  generated values differing from the committed fixture — a transformation of
  the kind ADR-028 Phase 2b deliberately removed when `strip_seed_block` died.

Either way `config` must stop printing a founder it has not verified.

---
