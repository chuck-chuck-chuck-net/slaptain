# ADR-052: Conservative and experimental — what slaptain owns of upstream's behaviour

**Status:** Proposed
**Date:** 2026-12-05

## Context

slaptain runs OpenLDAP and manages it. Some of what goes wrong in a slaptain
cluster is caused by slaptain, and some by slapd. The project has not kept the
two apart, and that has cost it.

Three cases make the difference visible.

**The purge stall (ADR-037).** `accesslog_purge()` deletes in one unpaced loop
holding the accesslog's single LMDB writer, so a provider's purge stalls that
provider's writes. The real fix is in slapd: pace the purge
(`olcAccessLogPurgeBatch`, blocked on ITS#10597). slaptain instead built a
rotation that moves the writes away from the purging pod, and a local
`logpurge` patch so the operator can set each pod's purge phase. It works and
it is measured. It also means the feature needs a patched slapd, and an
assessment of production readiness counted exactly that against the project:
it needs to run on a custom binary. A workaround for slapd's behaviour had
become part of how slaptain was judged.

**The pause freeze (2026-12-04).** A `cn=config` write pauses slapd until every
running operation has finished (`slap_pause_server`). A thread waiting to send
results to a consumer that has gone away without closing its connection waits
in `slapd_wait_writer()` with no limit while `olcWriteTimeout` is 0, which is
slapd's default. The pause waits for that thread, and the whole server answers
nothing until TCP gives up, 13 to 30 minutes later. Captured live on a mesh,
thread by thread. The trigger is a write the operator has to make; the
behaviour is slapd's.

**Durability (ADR-045).** slapd's defaults leave `contextCSN` exposed after an
unclean stop. Here a safe configuration of unmodified slapd exists: a syncprov
checkpoint. Choosing it needs no patch and no workaround; it is configuring
the software correctly.

**And the counter-case (ADR-036).** A pod rebuilt under its old serverID loses
the entries it wrote if it takes a write before they are back. slapd behaves as
designed. The condition exists because slaptain derives a serverID from a
StatefulSet ordinal and a StatefulSet rebuilds a pod under the same ordinal.
slaptain created it, so slaptain owns it.

ADR-039 already separates what is validated for production (tier 1) from what
is configurable and labelled (tier 2), and ADR-040 made the default image the
pure upstream build. Neither says how to classify a workaround for upstream's
behaviour, or who owns the upstream defect behind it.

## Options considered

**A. Work around upstream's behaviour wherever slaptain can.** Every defect
that hurts a cluster gets a slaptain-side fix, patches included. Rejected:
slaptain takes ownership of defects it cannot fix at their cause, every
workaround is code that has to track upstream's internals, and the product is
judged by its least conventional part. The purge rotation shows the cost.

**B. Document upstream's behaviour and do nothing else.** Rejected as the
whole answer: some mitigations are worth having, and slaptain is a research
vehicle as well as a product (ADR-039). Building and measuring a mitigation is
how evidence for an upstream fix is produced.

**C. Two flavours, with ownership decided by who creates the condition.**
Chosen.

## Decision

1. **Conservative is pure upstream, configured.** The conservative flavour of
   slaptain, the one meant for production, runs the unmodified upstream build
   (ADR-040) and changes slapd only through its configuration. A safe setting
   of upstream's own knobs belongs here (ADR-045); a patch never does.

2. **slaptain owns what its design creates, and inherits what upstream does.**
   The test is who creates the condition. A condition that exists because of a
   slaptain choice (an identity scheme, a reconcile pattern, a topology) is
   slaptain's to fix, in the conservative flavour (ADR-036). A condition that
   exists because of how slapd behaves is inherited, even when a slaptain
   action triggers it.

3. **Inherited behaviour is documented, not worked around, in the conservative
   flavour.** What it is, when it occurs, what it costs, and what slaptain does
   not do about it. Stated plainly, in one user-facing place, so that a reader
   judging production readiness sees a bounded product rather than an
   undisclosed risk.

4. **Mitigations of inherited behaviour are experimental.** Opt-in, off by
   default, best-effort, labelled wherever offered (ADR-039 tier 2), and
   carrying their evidence with them. A mitigation never makes slaptain the
   owner of the upstream defect, and its documentation says so: it reduces the
   impact of a slapd behaviour; the fix belongs upstream. A mitigation that
   needs a patched binary is experimental by definition.

5. **Upstream issues go upstream.** An inherited defect that slaptain can
   reproduce is reported upstream with the reproduction, in upstream's terms
   (as `docs/ITS-9398-REPRODUCTION.md` did), and tracked. A mitigation is not
   a substitute for the report.

## Consequences

- **The purge rotation (ADR-037) is experimental.** That was already its
  tier-2 standing under ADR-039; this ADR gives the reason and puts it first.
  Its documentation leads with it: a mitigation of slapd's unpaced purge,
  needs the patched image, not part of the conservative flavour. The
  conservative flavour runs pure slapd with the fleet-wide purge interval and
  documents the stall.

- **The pause freeze is documented and reported, not worked around.** A
  user-facing entry explains it; an upstream report carries the reproduction.
  The candidate mitigations (the operator deferring `cn=config` writes while
  `cn=Monitor` shows a connection waiting to write, or scheduling them outside
  known purge windows) are experimental backlog items. `olcWriteTimeout` stays
  at slapd's default of 0: any value is a workload-dependent tunable, since a
  live consumer that stops reading during its own purge looks like a dead one.

- **ADR-036's gate stays in the conservative flavour.** Its condition is
  slaptain's own.

- **ADR-045's checkpoint default stays in the conservative flavour.** It is
  configuration.

- **The e2e suite must not leave upstream conditions it created behind.** A
  spec that builds a lab condition (a cut that turns a peer's departure into a
  dead connection) cleans it up before the next spec, so that an inherited
  behaviour is not read as a failure of whatever runs next.

- **One user-facing document lists the inherited behaviour**: the purge stall,
  the pause freeze, ITS#9398, ITS#9580, the live-modify crashes of ADR-024, and
  what each costs. Written as a follow-up to this ADR.

## Related

- ADR-039: the two tiers this ADR maps onto; it adds the rule that a
  workaround for upstream's behaviour is tier 2.
- ADR-040: the pure default image the conservative flavour runs.
- ADR-037: the purge rotation, reclassified as experimental with its reason.
- ADR-045: a safe configuration of upstream, conservative by this ADR.
- ADR-036: a condition slaptain creates, owned by slaptain.
- ADR-030, ADR-024, ADR-034: earlier encounters with slapd's pause and
  live-modify behaviour.
