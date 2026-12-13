# ADR-031: A RID is a coordinate — (database, provider) — not an encoded address

**Status:** Accepted
**Date:** 2026-10-04

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **A RID is a coordinate:** `rid = 1 + segment·M + offset`, `M = P + S`;
  offset below `P` is the local pod at that ordinal, `P + siteIndex` the link
  to that peer site. `rid = 0` is never allocated.
- **The segment is declared:** `SlapdDatabase.spec.replication.ridSegment`
  replaces `ridBase` (`ridBase / 100`). The operator stores nothing; it
  refuses a shared or out-of-layout segment, and the charts refuse to render a
  collision.
- **Nothing dynamic enters a RID;** addresses, discovery order, fan-out and
  the answering remote pod change `provider=`, never the number.
- **The layout is mesh-scoped:** `SlapdMesh.spec.ridLayout`, default `P = 8`,
  `S = 12`. `S` bounds the highest `serverIDIndex`; an axis exceeded is refused.
- **Off-mesh peers declare `siteIndex`,** unique within the peer list.
- **A refused segment or an unresolvable peer withholds the whole stanza
  set;** an atomic `Replace` of a short set would delete links.
- **One link per (pod, peer site, database);** `replicasPerPeer >= 2` is
  refused until ADR-032. Discovery returns `(ordinal, address)` pairs.
- **Rejected:** `ridBase` blocks; derived dense packing (ADR-026 R2); a
  registry ConfigMap; a slot-keyed ledger and a status allocation (both built,
  then withdrawn).
- **Status:** built; the upgrade renumbers each stanza once. The withhold's
  cost measured on a three-site mesh (2026-12-06).
- **Open:** in-cluster stanzas for a stanza-less pod during a withhold
  (`docs/BACKLOG.md`); layout parity across sites is deployment discipline.
- **Related:** ADR-003, ADR-005, ADR-016, ADR-017, ADR-026, ADR-028, ADR-032.

## Context

ADR-003 gives each `SlapdDatabase` a `spec.replication.ridBase` and derives
every syncrepl stanza's RID from it: in-cluster peer `i` → `ridBase + i + 1`,
external connection `j` → `ridBase + 50 + j + 1`. The deployer picks the base by
hand, one per database, conventionally 100 apart.

The scheme encodes two coordinates — database and peer — into one integer by
slicing a 1000-value space into a 2-dimensional array. Because the space is
1000, any such slicing is square-root-shaped: roughly 30 by 30 if balanced, and
the 100-wide block we actually chose is 10 by 100. Both axes are reachable in
practice. The consequences were never written down:

- At most 10 databases per cluster. Nothing states this and nothing enforces it.
- At most 50 in-cluster replicas and 49 external connections per database.
  `spec.replicas: 60` silently walks in-cluster RIDs into the external half of
  the block; enough peers times `replicasPerPeer` walks the external half into
  the next database's block.
- `ridBase` carries `+kubebuilder:validation:Maximum=949`, which overflows for
  any database with an external peer: `949 + 50 + 0 + 1 = 1000`, and slapd
  rejects it with `syncrepl id 1000 is out of range [0..999]`. The value is
  only safe for a purely in-cluster database.
- Cross-CR uniqueness is "the deployer's responsibility" (already in
  `docs/BACKLOG.md`). ADR-003 claims the operator validates it; the operator
  does not.

The investigation started from an unrelated observation — a `contextCSN`
reading `#065#` where the operator had written serverID 101 — and that question
is a separate one, recorded in `docs/BACKLOG.md`. What it exposed along the way
is that slaptain applies near-identical decimal decade arithmetic to RIDs and to
serverIDs, two quantities that share no constraint, no scope, and no
representation. Two schemes that are *almost* the same are harder to hold in
your head than two that are plainly different.

## What slapd actually requires of a RID

Verified against the OpenLDAP 2.7.1 tree we build from (`images/openldap-deb/`),
2026-10-02. None of this is documented anywhere in the repo today, and the whole
decision rests on it.

The RID is the internal connection ID of that consumer's operations
(`syncrepl.c:2242`):

```c
op->o_connid = SLAPD_SYNC_RID2SYNCCONN( si->si_rid );
```

Real client connections are numbered above the reserved band
(`connection.c:53`):

```c
static unsigned long conn_nextid = SLAPD_SYNC_SYNCCONN_OFFSET;   /* 999 + 1 */
```

→ the 999 ceiling is not a convention; the RID space is carved out of the bottom
of the connid space (`slap.h:1874-1880`).

Hard requirements:

1. Range 0..999 (`SLAP_SYNC_RID_MAX`), decimal only — `parse_syncrepl_line`
   uses `lutil_atoi`, base 10, with no hex fallback, and the cookie renders
   `rid=%03d` (`ldapsync.c:77`).
2. Unique per *server*, not per database, because it is the connid. The scope
   is the whole pod, across every database's stanzas.
3. Supplied explicitly. `GOT_REQUIRED = (GOT_RID|GOT_PROVIDER|GOT_SEARCHBASE)`
   (`syncrepl.c:6674`), rejected at `:7185` if missing. Nothing in slapd
   allocates a RID.

What slapd does **not** require, which is what makes this ADR possible:

- No persistence. Consumer sync state lives in `si_cookieState`, allocated once
  per backend and shared by every stanza on it (`syncrepl.c:7779` hands later
  stanzas the first one's pointer; `:7789` allocates only for the first). The
  durable form is the database's own `contextCSN`, keyed by **SID**. Changing a
  RID therefore loses no sync position and forces no refresh.
- No agreement with the peer. My RID for you and your RID for me are unrelated
  integers.
- No semantics in the value. The three sites that test it —
  `be_shadow_update` (`backend.c:781`), and the `contextCSN`-update catchers in
  `syncprov.c:2573` and `accesslog.c:2069` — ask only `SLAPD_SYNC_IS_SYNCCONN`,
  i.e. "is this below 1000". Band membership is semantic; the number is not.
- The only RID-keyed lookup in the server (`syncrepl.c:610`) resolves a cookie
  passed on the command line with `-c`, which we never pass.

Two further findings bear on the design:

- slapd does not reject a duplicate RID. `add_syncrepl` has no such check: two
  stanzas with the same RID both load, share a connid, and become
  indistinguishable in the logs. A collision is silent.
- An `olcSyncrepl` value's only handle other than its content is positional —
  `X-ORDERED 'VALUES'` (`bconfig.c:769`), i.e. `{0}rid=101 provider=…`. That is
  the `olcDatabase={N}` shape ADR-026 R1 exists to warn about.

→ a RID is a pod-local label that must be stable and unique, and nothing more.

## Why the operator must own it anyway

Stability is not slapd's requirement; it is ours, from two places. The operator
needs a key to match the stanzas on a pod against the stanzas it wants, and
humans correlate `rid=NNN` across log lines during an incident (`si_ridtxt`
appears in nearly every syncrepl log line).

The key cannot be any other field. `searchbase` is identical across a database's
stanzas. `provider` is exactly what goes stale: a cross-site peer's pod IP
changes whenever that pod is replaced (ADR-016, measured 130-268 s to repair),
and repairing that stanza is the single most load-bearing reconcile we have.
Position is the ADR-026 R1 trap.

→ the RID is the primary key of our table of syncrepl stanzas. It has no value
in itself, but it must be stable, or we need a second index on top of it, which
buys nothing and costs more.

## Options considered

### Option 1: Keep `ridBase` blocks unchanged — rejected

The status quo: a hand-assigned base, 100 apart, `ridBase + i + 1` in-cluster
and `ridBase + 50 + j + 1` external. Rejected for the ceilings — 10 databases,
50 replicas, a `Maximum=949` that overflows for any database with an external
peer — and for deriving the external coordinate from a peer's *position* in a
list that discovery reorders.

**Note what is NOT rejected here, because the first draft of this ADR conflated
them:** that a human assigns the number. The decision below keeps declared
assignment and changes everything else — the stride, the proportions, the
meaning of the second coordinate, and who enforces uniqueness. Option 7 records
what it cost to confuse "this scheme is wrong" with "declaring a number is
wrong".

### Option 2: Dense packing derived from a canonical order — rejected

Assign RIDs by position in a canonically sorted list of all desired stanzas.
Stateless, uses the sum of stanzas rather than a product, no ceilings.

Rejected on ownership, not aesthetics. Stanzas for database A live on
`olcDatabase={N}` owned by CR A; B's live elsewhere. Inserting a database shifts
its successors' RIDs, so reconciling B would rewrite A's stanzas — state B's
controller does not own (ADR-026 R2). No controller is permitted to perform that
write.

The same objection kills the two neighbouring ideas. Hashing the slot and
probing on collision displaces a sibling's assignment, and with ~50 stanzas in
1000 slots at least one collision is ~71% likely. Ranking databases by
`creationTimestamp` is append-only and therefore stable until the first delete,
after which the choice is between shifting everyone (same violation) and leaking
the block forever.

→ stability under an append/delete workload requires recorded assignment. There
is no derivation that escapes it.

### Option 3: Each `SlapdDatabase` allocates its own RIDs — rejected

First-fit over 0..999, each controller reading its siblings' recorded
assignments and yielding on overlap by `(creationTimestamp, uid)`. Reading a
sibling's status is not an ADR-026 R2 violation, and the scheme converges.

Rejected because it buys concurrency we do not need and pays for it in
machinery: a conflict rule, a yield, a requeue, and a window in which two
databases hold the same RID. Allocation is rare. We would rather have one
authority dictate the numbers than have several controllers argue about them.

### Option 4: A `<cluster>-rid-registry` ConfigMap — rejected, narrowly

Genuinely more durable than status, precedented here (`<name>-database-dirs` is
an operator-owned ConfigMap holding derived data, ADR-013 amendment), and a
human can read and repair it.

Rejected because the durability only pays if losing the ledger were both likely
and unrecoverable, and it is neither (see Consequences). It costs a second
object with its own lifecycle, and the consuming controller would need a new
read and new RBAC where it already resolves `clusterRef` and holds the cluster
CR.

### Option 5: Rebuild the ledger by reading RIDs back from the pods — rejected

Attractive as a recovery path: the authoritative RIDs are in `cn=config` on the
pods, so a lost ledger could be re-imported rather than reassigned.

Rejected on precedent. `verifySeedExists` was exactly this pattern — read live
state to decide whether to act — and was reverted (ADR-012); ADR-025's withhold
belt was then deliberately built in the opposite direction; ADR-008's amendment
states the general rule as "unreadable evidence never counts toward True". A
rebuild path cannot distinguish *absent* from *unreachable*, and it reintroduces
double ownership on the allocator, which is the worst place for it. The
reconstruction is also imperfect where it matters: an in-cluster stanza's
ordinal reads off its stable pod DNS, but an external pod-routed stanza whose
provider IP has changed cannot be mapped back to its slot — the same
instability that made the RID necessary as a key.

→ we accept a renumber in the degenerate case in exchange for one owner and no
live-state dependency in the regular case.


### Option 6: A ledger keyed by replication slot — implemented, then withdrawn

The first implementation of this ADR. Every replication *slot* a cluster needs
— `<db>/in-cluster/<ordinal>` and `<db>/external/<peer>/<k>` — was derived from
the resolved spec each pass, allocated a number from the lowest free value above
a monotonic high-water mark, and recorded in `SlapdCluster.status`. A slot kept
its number forever; a slot that left the desired set was garbage collected.

It worked. It was mesh-validated on three sites: ~36 s to converge, no pod
restarts, no stanza set ever short, writes never interrupted. It is withdrawn
anyway, for one structural reason and one consequence of it.

**The slot key depended on the resolved topology.** Under `meshRef` a cluster's
stored CR carries no `externalPeers` at all — `applyMeshWiring` derives them
into the in-memory spec (ADR-028). So "this cluster has no external peers" is
both a legitimate state and the symptom of having asked before resolution, and
the derivation cannot tell them apart. Ask too early and the ledger holds
in-cluster slots only; the consumer derives the same short set, finds every one
of them assigned, and converges — which, because `olcSyncRepl` is written with a
single atomic `Replace`, *deletes* every cross-site stanza. Nothing errors.
`RIDLedgerHealthy` reads `True`, the database reads `Running`.

Ordering fixes it in the allocating controller. It does not fix it in the
consuming one, which re-derives the same slots from a cluster object it fetched
itself, and so must establish independently whether what it is judging was
resolved. The naive test — `meshRef` set and no peers ⟹ unresolved — withholds a
**single-site mesh forever**, since `mesh_derive` skips self. What shipped was a
disagreement detector: the ledger carries `<db>/external/*` slots while this
pass derived none ⟹ unresolved. Sound, and a runtime heuristic standing in for
an invariant that should have been structural.

**The consequence** is that a quantity which has no business being dynamic was
computed from the most dynamic input available. Around that choice accumulated:
a slot-key format that two call sites had to spell identically, an injectivity
check, a fan-out resolution that the allocator and the stanza builder had to
agree on exactly, a five-reason gate, and ~1700 lines of operator code against
the ~15 lines of arithmetic it replaced.

→ the failure was not the ledger. It was keying the ledger on something derived.
A coordinate that comes from *declared identity* has nothing to be stale about.

### Option 7: The operator allocates the segment into status — implemented, then withdrawn

The second implementation of this ADR. `SlapdCluster.status.ridColumns` mapped
each database to a lowest-free number, released on absence from the List,
written under a `resourceVersion` guard. It reached green: 58 unit cases, two
envtest specs, two independent reviews.

Withdrawn on the evidence those reviews produced, which is worth keeping
because none of it was visible when the option was chosen:

- **It broke decision 2.** Allocation follows per-site history, so two sites
  with the same databases and different deletion orders hold different numbers
  (the worked example is in decision 2). The cross-site legibility this ADR is
  built on cannot rest on that.
- **A status field derived from its own previous value is fragile in a way a
  guard does not fix.** The guard covered the ledger's own write; three
  unrelated status writes in the same pass applied the whole status object with
  `ForceOwnership`, so a pass that judged itself settled and wrote nothing left
  a stale map for them to publish — deleting a column allocated moments
  earlier. Reproduced in envtest.
- **It carried three hazards nothing else needed:** release coupled to
  ADR-005's finalizer, the stale-read renumber, and a failed List reading as an
  empty database set.

Against which it bought exactly one thing: nobody has to choose a number. The
original rejection of declared assignment (Option 1) rested on cross-CR
uniqueness being unenforceable — which was never true of the charts, and is not
true of the operator either, since it already lists every database in the
namespace. Enforcement is roughly twenty lines; the allocator was four hundred
and fifty.

→ the problem this ADR set out to solve was the *space* — two linear degrees of
freedom in a square 1000 — and `P + S` solves it without allocating anything.

## Decision

### 1. A RID is a coordinate in a static matrix

```
rid = 1 + segment·M + offset              M = P + S

offset <  P   →  a provider at MY OWN site, at pod ordinal `offset`
offset >= P   →  MY LINK to peer site `offset − P`
```

| term | meaning | source |
|---|---|---|
| `segment` | which database | **allocated** — the only allocated quantity in the scheme |
| `offset` | which provider, in two blocks | structural (see below) |
| `P` | max pods per site | mesh-scoped constant (see 5) |
| `S` | **the exclusive upper bound on a site's `serverIDIndex`** — not a site count (see 5) | mesh-scoped constant |

The offset is two blocks, because a provider at your own site and a provider at
another site are reached differently:

- **The local block, `P` wide, indexed by pod ordinal.** A site is a full
  in-cluster mesh, so every other pod is a distinct provider and the ordinal
  names it. A pod's own slot is never written, and is not reclaimed — see
  below.
- **The remote block, `S` wide, indexed by the peer's `siteIndex`.** A pod holds
  **at most one** syncrepl link to any peer site (decision 9), so one slot per
  peer site is enough, and the peer's declared site index names it. Your own
  site's entry in this block is dead space.

`rid = 0` is never allocated, so a zero is always a bug and never a coordinate.
That is not only our hygiene: `SLAPD_SYNC_RID2SYNCCONN(rid)` is the identity
(`slap.h:1881`) and slapd already uses connid `0` for its own outbound client
connections (`connection.c:437`, `CONN_IS_CLIENT`), which
`SLAPD_SYNC_IS_SYNCCONN` then reports as a sync connection. Whether that is
exploitable is unverified; reserving the value costs one segment out of 49 and
removes the question. The Go argument stands on its own anyway — `int32`'s zero
value is what a forgotten assignment produces, and a scheme in which that is a
legal coordinate cannot tell the two apart.

**What the coordinate names.** For a local provider, the database and the exact
pod. For a remote one, the database and the **peer site** — not which pod at
that site currently answers. That is deliberate: which remote pod serves a link
is a runtime selection that changes when the far end is replaced or
unavailable, and binding the RID to it would move the number every time. The
stanza's own `provider=` says which pod; the RID says which link.

Two slots per segment are structurally dead — your own ordinal in the local
block, your own site in the remote block. Reclaiming them would make the offset
depend on who is reading, which is exactly the uniformity decision 2 is built
on. Two slots out of twenty is the price of a decode that does not need to know
where it is standing.

### 2. Everything dynamic stays out of it

A provider's *address* changes — a pod is replaced, an IP is reassigned, a
remote fleet scales. Its *identity* does not. Discovery's entire job is
answering "what address is provider (site, ordinal) on right now"; it has no
part in deciding the provider's number.

This is the whole difference from Option 6, and three properties follow:

- **The provider half of a RID is globally identical.** `siteIndex` and
  `ordinal` are declared, so the part of the number naming *which server* means
  the same thing at every site in the mesh.

  **The segment half is identical too — but only because the segment is
  declared, and this took two tries to get right.** ADR-028 applies one values
  file at every site, so a database's `ridSegment` is the same number
  everywhere by construction.

  An intermediate design allocated the segment per cluster instead, and the
  property did not survive it: two sites holding the same database set could
  hold different numbers, because allocation followed deletions that happened
  at different times. Site A creating `a, b, x`, deleting `a` and adding `c`
  holds `{c:0, b:1, x:2}`; site B joining later and allocating the same set
  from scratch holds `{b:0, c:1, x:2}` — database `b` on its own pod 0 reading
  `rid=21` at A and `rid=1` at B. That is recorded here because it is the
  sharpest argument for decision 3's choice: a cross-site property cannot rest
  on per-site history.

  So correlating a RID across sites needs no decoder, and `slctl decode` needs
  no cluster state at all beyond the layout.

- **Remote churn stops rewriting `cn=config`.** Today `discoverRemotePeerAddresses`
  drops non-`Running` pods and sorts the survivors by IP string, so an unrelated
  remote pod blipping permutes the list and every local pod rewrites its whole
  stanza set. Under a provider coordinate, the stanza that names that provider
  gets a new `provider=` and nothing else moves.
- **Fan-out is not a dimension.** Wiring decides which cells of the matrix are
  populated, never what a cell's coordinate is, so a topology change adds and
  removes stanzas and renumbers nothing. The allocator and the stanza builder
  no longer have to agree on a connection count.
- **Which remote pod answers is not a dimension either.** The remote slot is
  keyed by peer site, so reselecting the far end — it was replaced, it went
  away, discovery saw it late — changes `provider=` and leaves the RID alone.

### 3. The segment is declared, and the operator refuses a collision

`SlapdDatabase.spec.replication.ridSegment` — an integer `0..C-1`, set by
whoever declares the database, exactly where `ridBase` used to sit.

The operator allocates nothing and records nothing. It **validates**: on every
cluster reconcile it reads the same-namespace `SlapdDatabase`s naming this
cluster and refuses when two declare one segment, or when a segment falls
outside the layout's `0..C-1`. A refusal names both databases and withholds
stanza convergence (decision 6); it never reassigns, because the number is the
user's to choose and silently moving it would rewrite `cn=config` on every pod.

**Why declared rather than allocated.** An earlier implementation allocated the
segment into `SlapdCluster.status` and is recorded below as a withdrawn option.
The short version: allocation buys one thing — nobody has to pick a number —
and costs the two properties this ADR is built on. A declared segment is
identical at every site by construction, because ADR-028 applies one values
file everywhere, which is what makes decision 2's cross-site legibility true
rather than aspirational. And a number that lives in `spec` cannot be lost,
renumbered by a stale read, or deleted by an unrelated status write.

**Uniqueness is enforced where it can be.** Two layers, neither sufficient
alone:

- the `slapd-mesh` and `slapd` charts already refuse to render two databases
  sharing a segment, which catches the common path, since a mesh declares every
  database in one values file;
- the operator refuses it at reconcile, which catches what the chart cannot: a
  CR applied by hand, or two charts in one namespace.

ADR-003's original rule was the first layer only, and called cross-CR
uniqueness "the deployer's responsibility". The second layer is what retires
that phrase.

**A segment is free the moment nothing declares it.** There is no release
protocol and no finalizer coupling: delete the database and its number is
simply unused. A new database may reuse it, and reuse is safe for the same
reason ADR-005 already guarantees — the deleted database's stanzas come off
every pod before its CR goes away.

### 4. Off-mesh peers declare their site index

Under `meshRef` the row is the peer site's `serverIDIndex`, which ADR-028
already requires to be declared and unique. A hand-written `externalPeers[]`
entry has no such declaration, so it gains `siteIndex`, required when the
cluster replicates and it is not under `meshRef`.

This is hand-assigned data, which `ridBase` also was — and the difference is the
scope. `ridBase` had to be unique across *CRs*, which no admission rule can
check, which is why it stayed unenforced deployer paperwork. `siteIndex` must be
unique within *one CR's peer list*, which is a CEL rule on the list itself. The
API server refuses a duplicate.

**The local site has no index in this scheme, and an earlier draft of this
decision said it did** (`serverIDBase / 100`). It is unused: decision 1 indexes
the local block by *pod ordinal*, not by site, so a provider at your own site
is reached without ever naming your own site. Hazard 5 of `docs/RID-PLAN.md`
was written around the same mistake — it claimed the local index could collide
with a peer's, which cannot happen: a peer's slot is `P + siteIndex`, in the
remote block, and the local block is `0..P-1`. The two never overlap.

What *is* a collision is two **peers** declaring one `siteIndex`, which the CEL
rule above refuses and the operator refuses again for hand-applied CRs.

A peer declaring the same index as the site it is configured on is harmless —
it occupies one remote slot like any other — and is left alone rather than
refused: catching it would require deriving a local index that nothing else
needs, from a `serverIDBase` that is only a decade by convention. Found while
briefing M4, 2026-10-05.

### 5. The envelope is mesh-scoped, and exceeding it is a refusal

`P` and `S` live on **`SlapdMesh.spec.ridLayout`**, defaulting to `P = 8`,
`S = 12` → `M = 20`, `C = 49` databases.

They are mesh-scoped and not operator-scoped, and that is the whole point.
Decision 2's global legibility holds only if every site computes the same
number for the same provider, so the layout must be one value that cannot
differ per site. An operator flag is exactly a per-site fact (ADR-028 §4 keeps
precisely one of those, `SITE_NAME`), so two sites could be deployed with
different layouts and nothing would notice until a RID read at one site meant
something else at another. A field on the mesh object is byte-identical at
every site by construction.

**That is the argument, not yet the mechanism.** An earlier draft of this
decision said ADR-028's parity check — existence plus a hash — "already catches
divergence". It does not: the parity signal is still unimplemented (ADR-028
Phase 6), so today two sites of one mesh can be deployed with different
`ridLayout` and nothing notices. The consequence is worse than a different
`C`: a different `M` makes every RID at one site decode to a different
coordinate at the other. Until parity lands, identical layout is a deployment
discipline — which is exactly what the `slapd-mesh` chart exists to enforce,
since the field is set once in one values file. Recorded by the M3 conformance
review, 2026-10-05. A cluster with no `meshRef` uses the
defaults; its RIDs only have to be self-consistent, since cross-site agreement
is a legibility property and not a correctness one.

Changing the layout renumbers the mesh. That is permitted, not forbidden: it
costs exactly what this ADR's own upgrade costs — one `cn=config` write per pod
per database, no restart, no resync — and the field documents it. A change that
would leave `C` below the number of databases already declaring a segment is
refused instead.

Because a segment is `P + S` wide and not `P · S`, headroom on both axes is nearly
free:

| `P` | `S` | `M = P+S` | databases |
|---|---|---|---|
| 4 | 6 | 10 | 99 |
| 6 | 10 | 16 | 62 |
| **8** | **12** | **20** | **49** |
| 8 | 16 | 24 | 41 |

The last row is the argument in one line: the same segment width that bought 4
pods and 6 sites under a `P · S` layout buys 8 pods and 16 sites under this
one.

`C = floor(999 / M)`, not `1000 / M`, because `rid = 0` is reserved — the one
segment that reservation costs.

**`S` bounds the site INDEX, not the site population**, and the sizing table
reads like a count — which is the trap. A peer's slot is `P + siteIndex`, so
what must fit under `S` is the highest `serverIDIndex` any site declares, not
how many sites there are.

ADR-028 originally bounded that index at 40 (slapd's `olcServerID` caps at
4095, so index 40 is the last whole decade) and expected gaps, since a
decommissioned site's index is retired rather than reused. Those two together
would let a mesh of three sites climb past `S` over its life.

**ADR-031's layout governs and ADR-028 yields** — amended there on the same
day. The later, more specific constraint wins; an older ceiling is not a reason
to re-open a decision whose trade-offs were costed. A site's `serverIDIndex`
must be strictly below `maxSites`, validated **against the layout the mesh
declares** rather than against a hardcoded constant, so an unaddressable index
is refused at admission. Gaps stay legal and the index space is simply finite:
a mesh that retires indices spends a budget, and exhausting it means widening
`maxSites` at the cost of one renumber.

Exceeding any axis is a refusal naming which one and what the ceiling is. It is
never a wrap, never a silent collision.

Three consequences of the arithmetic that an implementation has to get right
and the formula alone does not state. They are here because the first reader to
use this ADR as an executable spec found all three missing (M2 test author,
2026-10-05):

- **The matrix does not fill slapd's band.** The largest RID a layout can
  produce is `C·M`, not 999: at the default that is 980, leaving 981..999
  permanently unusable. A reader who assumes the band is the matrix will size
  something wrong. A RID in that gap is not ours, and `Decode` refuses it —
  which puts an obligation on `slctl`, below.

- **A zero `Layout` must refuse, not divide.** Defaulting runs on the API
  server's path and nowhere else, so a Go zero value, an unmarshalled CR or a
  cluster with no `meshRef` can reach the arithmetic with `P = S = 0`.
  `SegmentWidth` and `MaxSegments` answer 0 for an unusable layout, and every
  coordinate function refuses with the invalid-layout error. The package holds
  this line itself rather than trusting a caller to have defaulted.

- **`P = 1` and `S = 1` are legal.** A single-pod standalone cluster is a
  configuration, not a typo. The lower bound is "at least one usable segment",
  nothing stricter.

### 6. A refused segment withholds stanzas, and a withhold leaves them alone

A `SlapdDatabase` whose segment collides with another's, or falls outside the
layout, writes no stanzas and reports `Degraded` with the reason naming the
other database or the ceiling. It does **not** converge toward an empty set:
`olcSyncRepl` is written with one atomic `Replace`, so a short set is a
deletion. The same rule covers a coordinate outside the envelope — refuse the
whole pod's stanza set, report, requeue.

The check is a comparison over the cluster's own databases. There is no stored
state to read back, so there is no ordering question between the two
controllers and no window in which a database's number is not yet known.

### 7. Nothing about a RID lives in status

Deliberately recorded as a decision, because the withdrawn implementation put
it there and the failure modes that followed were not obvious in advance: a
stale read renumbering the cluster, and — found in review — three unrelated
status writes in the same pass deleting a number the ledger had just assigned,
because server-side apply of a whole status object drops map keys the applier
no longer carries.

`status` describes what the operator observed. A RID is an input to what the
operator writes. Keeping the two apart removes a class of bug rather than
guarding against it.

### 8. `spec.replication.ridBase` becomes `spec.replication.ridSegment`

Same place, same shape, same requirement (present unless
`replication.enabled: false`), different meaning: a 0-based segment number
rather than a literal base address. The `Maximum=949` that overflowed for any
database with an external peer is gone; the bound is the layout's `C`.

For every deployment following the documented convention the migration is
`ridSegment = ridBase / 100` — `0 → 0`, `100 → 1`, `200 → 2`. The field is
renamed rather than reinterpreted so that an unconverted manifest fails loudly
on apply instead of `ridBase: 0` quietly continuing to mean the right thing
while `ridBase: 100` quietly means something new.

**On the name.** `ridColumn` and `ridBlock` were rejected for importing a
dimensionality the space does not have — a database owns `M` *consecutive*
RIDs, a line and not a grid. `ridIndex` was rejected for colliding with
`olcDatabase={N}`, which ADR-026 R1 exists to warn about and which counts
databases this number does not. `ridSlice` is the most natural English word
and was rejected only because `slice` is Go's most common noun and the field
appears in Go signatures. `ridPage` collides with LDAP's paged results
(RFC 2696). `segment × stride + offset` is a familiar addressing idiom and
collides with neither domain.

### 9. At most one syncrepl link per (pod, peer site, database)

The remote block is `S` wide because a pod never opens two connections to the
same peer site for one database. This is an invariant the operator enforces,
not an assumption it makes: a configuration that would produce a second link is
refused, naming the peer.

It is satisfied by the topology as deployed today — `replicasPerPeer: 1` is
exactly one link per pod per peer site — and violated only by
`replicasPerPeer >= 2`, which is therefore refused until ADR-032 redefines the
quantity as links per **site pair**, spread across distinct local pods. The
redundancy `replicasPerPeer >= 2` was added for (ADR-028 amendment,
2026-09-28: "a second route when the remote pod at the far end goes away") is
obtained two better ways here: site-level `R` gives it without duplicating a
pod's own WAN path, and a site-keyed remote slot means the far end going away
costs a reselection and not a renumber.

This is the one place where ADR-031 depends on a wiring decision. The
dependency is one-directional and narrow — this ADR states the invariant,
ADR-032 designs wiring that respects it — and the starting state satisfies it,
so nothing has to land in a particular order.

## Consequences

- **The upgrade renumbers every stanza once** — one `cn=config` write per pod
  per database. No restart, no resync, no data movement: slapd keys durable sync
  state on SID, never on RID. See `docs/UPGRADING.md`.
- **There is nothing to lose.** Every term of a RID is declared or structural,
  so no operator state can go stale, be renumbered by a concurrent write, or
  need recovering. A number changes only when a human changes it.
- **`slctl` can decode a RID**, at any site, with no cluster state. At the
  default layout (`M = 20`): `317` → `316 = 15·20 + 16`, so segment 15 and
  offset 16. The offset is not below `P`, so it is a remote slot, naming peer
  site `16 − P` = 8. A decode subcommand becomes worth having, and it needs no
  cluster state at all — the segment maps back to a database by reading any
  site's CRs, since every site declares the same number.
- **Hazard 6 stops existing** for the RID path. The address-resolution hazard it
  rode on does not: a peer with no resolved addresses still yields a short
  stanza set, which `slapddatabase_controller.go:135` already handles by
  stalling, and which `docs/BACKLOG.md` tracks for three other paths.
- **Discovery must return ordinals.** `discoverRemotePeerAddresses` returns bare
  IPs today. It returns `(ordinal, address)` pairs after this, with the ordinal
  parsed from the StatefulSet pod name and a **refusal** — not a positional
  fallback — if that parse ever fails. Three rules the parse needs that the
  sentence above does not imply, all found by the M1 test author (2026-10-05):

  - **The prefix matters, not just the tail.** "last dash wins" plus "the tail
    must round-trip through `FormatInt`" does *not* reject `slapd--1`: it
    splits into prefix `slapd-` and tail `1`, which round-trips, and parses as
    ordinal 1. The refusal has to come from the prefix — a Kubernetes object
    name cannot end in a dash, so no StatefulSet is named `slapd-`.
  - **Filter before parse.** Only a pod that would otherwise have become a
    provider may trigger the refusal. Parsing first means one unrelated
    `Pending` pod matching the label selector refuses the entire peer, and
    under the atomic `Replace` that peer's stanzas then sit untouched
    indefinitely. A refusal must be caused by something that was about to be
    used.
  - **Two providers claiming one ordinal is a refusal naming both.** Reachable
    only if the selector catches two fleets — a leftover pod from a renamed
    StatefulSet, a hand-applied label — so it is defensive rather than
    expected. It is cheap, and the alternative is a silently preferred
    provider.

- **A remote pod's ordinal is not part of its RID**, and it is worth saying so
  because the opposite is the natural reading of "a RID is keyed on provider
  identity". Decision 1 keys the remote slot on the peer **site**, so the
  remote ordinal never enters a coordinate. What it is for is **identity-based
  selection** — ADR-032 decision 2 picks a link's far end as `localOrdinal mod
  P_remote`, by ordinal and not by position in a discovered list — and stable
  `provider=` attribution. The stakes of a misparse are therefore "this pod
  replicates from the wrong remote server", not "two stanzas share a RID".
  Lower, but not low.

- **`uri` and `podAddresses` peers need providers built too.** Neither goes
  through pod discovery, so neither produces a `DiscoveredProvider` on its own,
  and the consumer must construct one: list index is the ordinal for
  `podAddresses`, and a `uri` peer is a single provider at ordinal 0. Both
  modes are currently untested (`docs/BACKLOG.md`), which is exactly how this
  would have fallen between two milestones.
- **`podAddresses` mode gains a documented meaning for list position**: index =
  provider ordinal. Reordering the list renumbers.
- **`uri` mode** is one opaque provider: ordinal 0, and — like `podAddresses` —
  a `siteIndex` typed by hand, since neither mode is derived from a mesh and
  nothing else can supply the remote block's index. Both modes are untested
  (`docs/BACKLOG.md`), so this requirement reaches a user before it reaches a
  test.
- **Read replicas stay free.** They consume from the same providers, so their
  stanzas carry the same RIDs. An RO pod is never a provider, so its own ordinal
  never enters a coordinate.
- **Two slots per segment are structurally dead** — a pod's own ordinal in the
  local block, its own site in the remote block. The matrix stays uniform
  rather than dense, which is the trade decision 1 makes deliberately.
- **A RID outside the matrix needs a softer answer in `slctl` than in the
  operator.** `Decode` refuses 981..999 because they are not coordinates, which
  is right for the operator and wrong for a diagnostic: a human pasting a RID
  off a pre-upgrade stanza deserves "inside slapd's band, outside this mesh's
  matrix", not an error.

  **This generalises, and the generalisation is the design.** A diagnostic has
  no failure channel for a number it was asked about — it has *answers*. Five,
  each a different thing a human then does: a coordinate; `rid = 0`, reserved,
  so look for a forgotten assignment; inside slapd's band but above `C·M`, so
  look for a pre-renumber stanza; outside 0..999, so it is not a replica ID at
  all; and a layout that can produce no segment, so the fault is the layout and
  not the number. Giving the decoder no error channel is what makes that
  structural rather than a courtesy somebody has to remember — recorded
  2026-10-05, when the `rid decode` surface was pinned and only the first of
  the five turned out to be written down.
- **An unresolvable external peer withholds the database's whole stanza
  convergence, in-cluster stanzas included.** That is the honest consequence of
  decision 6 meeting an atomic `Replace`: a set omitting one peer is a deletion
  of that peer's links, so the pass writes nothing rather than converging a
  short set. The cost is a behaviour change — a permanently broken peer (a bad
  kubeconfig, say) now blocks in-cluster replication too, where it used to cost
  only its own links. Nothing is deleted, because on a first bringup nothing
  exists yet; what is lost is progress, and the mitigation is the diagnosis:
  the refusal names the peer and its cause, with a distinct reason per cause,
  so this never reads as "replication is just not working". The cleverer
  alternative — converge everything else and preserve only the unresolved
  peer's current stanzas, which the RID coordinate now makes identifiable via
  `Decode` — is recorded in `docs/BACKLOG.md` and deliberately not taken before
  the design has met a real slapd.
- **`replicasPerPeer >= 2` is refused** until ADR-032 replaces it (decision 9).
  The only shipped use is an e2e knob added 2026-09-28; the redundancy it was
  added for is what ADR-032's site-pair `R` provides.

## Scope

In: the RID scheme, the declared segment and its collision refusal, the
stanza withhold, discovery returning ordinals, the `ridBase` rename, the
upgrade note.

Out: serverID allocation (ADR-017, unchanged and deliberately not unified — see
Context on two almost-identical schemes being worse than two different ones);
the three unguarded `Replace` paths in `docs/BACKLOG.md`; heartbeats; anything
ITS#9398.

## Related

- ADR-003 — operator owns syncrepl configuration; its per-database `ridBase`
  rule is superseded here.
- ADR-005 — the finalizer that makes segment reuse safe.
- ADR-016 — pod replacement invalidates peer addresses; the reason a RID cannot
  be keyed on one.
- ADR-017 — `olcServerID` is a bare integer; `serverIDBase` supplies the local
  site index.
- ADR-026 — R1 positional `olcDatabase={N}`; R2 not writing state you do not
  own, which rejected Options 2 and 3.
- ADR-028 — the mesh layer; `serverIDIndex` is the site coordinate this ADR
  reuses.

## Amendment (2026-12-06): a withhold leaves a pod that has no stanzas without any

Decision 6 withholds a database's whole stanza set rather than write a short
one, and the same rule covers an external peer that cannot be resolved: the
pods keep the stanzas they have. That reasoning assumes the pod has stanzas.

Measured on a three-site mesh with one site's links cut: a read-write pod of
the cut-off site, rebuilt during the cut, was given no `olcSyncRepl` at all,
in-cluster stanzas included, until 11 s after the links returned. It could not
refill from the pods beside it and stayed empty for the length of the cut,
held read-only by ADR-036's gate.

So the withhold has a cost the decision did not state: a site cut off from its
peers cannot restore its own redundancy after losing a pod. The decision stands
as written; whether a pod with no stanzas should receive the in-cluster part of
the set is open and recorded in `docs/BACKLOG.md`.

## Amendment 2026-12-13: corrections

- Related, "ADR-017 — `olcServerID` is a bare integer; `serverIDBase` supplies the local
  site index": decision 4 states that the local site has no index in this scheme and that
  `serverIDBase` is unused for RIDs. The code agrees: an in-cluster RID is
  `layout.Local(segment, ordinal)`, with no site index
  (`operator/internal/controller/ridstanza.go:86`). The Related entry is a leftover of the
  earlier draft decision 4 disowns. ADR-017 is related only because `olcServerID` and the
  RID are separate numbers.
