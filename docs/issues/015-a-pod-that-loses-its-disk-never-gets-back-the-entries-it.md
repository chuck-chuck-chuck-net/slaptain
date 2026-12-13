---
id: 15
title: "A pod that loses its disk never gets back the entries IT wrote, and every health signal says it did"
state: open
labels: []
created: 2026-10-16
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #15 A pod that loses its disk never gets back the entries IT wrote, and every health signal says it did

ADR-012 case 2 says a pod that loses its data is restored by replication. It is
restored **except for the entries that pod itself authored**, and the gap is
invisible to every check slaptain has.

## Measured (2026-10-16, single site, 3 RW pods, OpenLDAP 2.7.1)

Under a ~10 writes/s load driven to all three pods, `slapd-0`'s three PVCs were
deleted and the pod force-replaced. It resynced, went Ready, and settled
**313 entries short** of its peers — stably, over the following fifteen minutes:

```
slapd-0: 5236      slapd-1: 5549      slapd-2: 5549
```

Every one of the 40 sampled missing entries carries `entryCSN …#001#` — the
**rebuilt pod's own serverID** — and was written by the previous incarnation of
that pod shortly before its disk was destroyed. The peers hold all of them.
Nothing is missing in the other direction.

Meanwhile:

- `ReplicationConverged = True/CSNsMatch`, and every pod reports an **identical
  contextCSN** for the database;
- `slctl inspect --short`: **15 passed, 0 warnings, 0 failed**, including
  `csn-convergence`, `suffix-visibility` and `suffix-uuid-agreement`;
- new writes replicate to the rebuilt pod normally — probed explicitly, a fresh
  entry written on `slapd-1` appeared on `slapd-0` within ten seconds.

So the cluster is healthy by every signal it publishes, and permanently short
of data on one pod.

## Mechanism — confirmed by an A/B rebuild (2026-10-16)

The rebuilt pod logs **zero** `do_syncrep2: … CSN too old, ignoring` lines
(`syncrepl.c:1282`, at this fixture's sync log level), so the entries are not
offered and refused — they are never sent. Two rebuilds of the same pod, alike
in every respect except one write, say why:

| | rebuild kept **write-free** until resynced | rebuild **written to** the instant it answered |
|---|---|---|
| own-sid entries recovered | **50 of 50** | **0 of 50** |
| its `contextCSN` for its own sid | came back at the **pre-crash** value | stands at the **trigger write** |

In the second run the trigger write landed 40 s after the last entry it was
meant to recover, under the same serverID:

```
uid=caseB-50     entryCSN 20261016165209.962239Z#000000#003#000000   (lost)
uid=trigger-write entryCSN 20261016165249.621216Z#000000#003#000000   (the one local write)
```

**So the cookie's per-sid watermark is the whole mechanism.** A pod that comes
back empty and writes nothing asks its peers for everything, its own prior
authorship included, and gets it. One local write stamps its own serverID with a
CSN *later* than everything its predecessor wrote — and a provider has nothing
to send for a sid the consumer claims to be current on. The window is not a
race measured in milliseconds: it stays open until the pod is caught up, and it
closes permanently the moment anything writes.

That second rebuild left the pod **1260 entries short** of its peers (4391 vs
5651) — its entire authorship history, not merely the markers — while
`ReplicationConverged` read `True/CSNsMatch` and `slctl inspect` reported
15 passed, 0 failed.

## Why it matters beyond this experiment

- **ADR-012 case 2 is overstated as written.** "Lose one pod's data, syncrepl
  recovers" holds for everything except that pod's own authorship — which, on a
  multi-provider cluster taking writes on every pod, is a share of the data
  proportional to that pod's traffic.
- **ADR-023 rolling replacement rebuilds pods one ordinal at a time.** If a
  replaced pod returns with the same serverID and takes a write before it is
  fully caught up, this is the same situation, deliberately, once per pod.
- **It is the ADR-025 lesson again**: CSN health reads clean while the data
  diverges. Our strongest convergence signal compares a watermark, and a
  watermark cannot see entries nobody will ever send.

## Directions, none of them taken yet

1. **Detect it.** A per-pod entry count, or an entryUUID-set comparison, in
   `slctl inspect` — something that compares *contents* rather than
   watermarks. Cheap, and it would have caught this in seconds.
2. ~~**Test the hypothesis.**~~ **Done, 2026-10-16** — see the A/B table
   above. Which promotes the rule to a design question slaptain can actually
   answer: **a pod that lost its data must stay out of the client Service until
   it has converged.** Readiness is exactly that lever, and ADR-030 deliberately
   left it alone — it chose "Ready means slapd answers LDAP" and deferred
   data-convergence readiness where ADR-013 had already parked it. This is the
   argument for picking it up: a NotReady pod leaves the ClusterIP Service and
   takes no client write, while headless DNS still publishes it (ADR-030
   already made that true), so replication keeps feeding it. The cost is the
   one ADR-013 named — defining "converged" — and the benefit is no longer
   hypothetical.
3. **Give a rebuilt pod a fresh serverID.** Then its peers' entries are foreign
   to it and arrive normally. This collides with ADR-017/ADR-028, where the
   serverID is derived from the ordinal — so it is a real design question, not
   a switch.
4. **Rebuild from data, not from replication.** ADR-014's restore path
   (`slapcat` a peer, `slapadd` the new pod) does not consult cookies and has
   no own-sid blind spot. That may be the honest answer for a pod that lost its
   disk, with syncrepl only catching up the tail. Developed in its own entry
   below — four open hazards and two measurements that would decide it.

## What this is not

It is not ITS#9398. That hunt is what produced this: six rounds of torture
(unclean kills, PVC loss, a new serverID killed before checkpoint, a
scale-down retiring two sids) failed to provoke a single `sync cookie is stale`
line on a single site, with and without the ADR-034 session-log source and
accesslog checkpointing. The storm stayed away; this came out instead.
