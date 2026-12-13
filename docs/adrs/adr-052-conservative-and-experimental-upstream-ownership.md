# ADR-052: Conservative and experimental — what slaptain owns of upstream's behaviour

**Status:** Accepted 2026-12-13 (proposed 2026-12-05, revised 2026-12-06 before acceptance).
**Date:** 2026-12-05 (revised 2026-12-06, before acceptance: the reference
point comes first, and the classification has two axes)

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **The reference is a well-run, human-operated slapd, not a perfect one.**
  slaptain operates unmodified slapd correctly; a flaw of slapd is fixed in
  slapd (configuration, or upstream), never taken over.
- **Two axes:** the binary (unmodified or patched, ADR-040) and the operator's
  behaviour (validated or experimental, ADR-039). A feature stands no higher
  than what it requires, so "patched + validated" is empty.
- **The conservative flavour** is the unmodified binary operated correctly:
  safe knob settings (ADR-045) and the right order of interventions (ADR-036).
- **Inherited behaviour is documented** in `docs/SLAPD-BEHAVIOUR.md`.
- **A mitigation is experimental** (opt-in, off by default, labelled, with its
  evidence) and changes no ownership. Upstream issues go upstream with a
  reproduction.
- **Applied:** the purge rotation (ADR-037) is experimental via its patch.
  The pause freeze's lever is `olcWriteTimeout`, offered as
  `spec.tuning.writeTimeout` with no default, converged live since ADR-056;
  `spec.configWriteGuard` is withdrawn (ADR-002). The e2e suite cleans up the
  lab conditions it creates.
- **Rejected:** work around upstream wherever possible (owns defects it cannot
  fix); document only (no room for research mitigations).
- **Status:** Accepted 2026-12-13 (proposed 2026-12-05, revised 2026-12-06 before acceptance).
- **Related:** ADR-002, ADR-024, ADR-030, ADR-034, ADR-036, ADR-037, ADR-039,
  ADR-040, ADR-045, ADR-056.

## Context

slaptain runs OpenLDAP and manages it. Some of what goes wrong in a slaptain
cluster comes from slaptain, and some from slapd. We have not kept the two
apart, and the product is then judged by slapd's flaws and by our workarounds
for them.

"Is slaptain production ready" needs a reference point. Ours is a well-run,
human-operated slapd deployment: N-way multi-provider, multi-site, on VMs. Such
a deployment runs an unmodified slapd, configures it with care, sequences its
own interventions, and lives with what slapd does. A slapd without flaws does
not exist and is not what we compare with.

Four cases show where the line runs.

**The purge stall (ADR-037).** `accesslog_purge()` deletes in one unpaced loop
while it holds the accesslog's single LMDB writer, so a provider's purge stalls
that provider's writes. The fix belongs in slapd: pace the purge
(`olcAccessLogPurgeBatch`, blocked on ITS#10597). We built a rotation that
moves the writes away from the purging pod, and a local `logpurge` patch so
that the operator can set each pod's purge phase. It works and it is measured.
It also needs a patched slapd, and a review of production readiness counts a
custom binary against the product. A workaround for slapd's behaviour had
become part of how slaptain is judged.

**The pause freeze (2026-12-04).** A freeze needs two things on one pod. A
`cn=config` write pauses slapd until every running operation has finished
(`slap_pause_server`). A thread that sends to a consumer which no longer reads
waits in `slapd_wait_writer()`, without limit while `olcWriteTimeout` is 0,
slapd's default. The pause waits for that thread, and the server answers
nothing until the consumer reads again or TCP gives up, 13 to 30 minutes
later. We captured it live on a mesh, thread by thread. The operator's write is
the trigger; the unbounded wait is slapd's, and slapd has a setting for it.

**Durability (ADR-045).** slapd's defaults leave `contextCSN` exposed after an
unclean stop. A safe configuration of unmodified slapd exists: a syncprov
checkpoint. Choosing it is configuring the software correctly.

**The rebuilt pod (ADR-036).** A node rebuilt under its old serverID loses the
entries it wrote if it takes a write before they are back. slapd behaves as
designed, and a human who rebuilds a node faces the same; a careful one keeps
writes away until the node has caught up. slaptain rebuilds pods by itself and
routes writes to them at once, so it has to take the same care, and it can,
with slapd's own `olcReadOnly`.

ADR-039 separates what we have validated (tier 1) from what is configurable and
labelled (tier 2). ADR-040 made the default image the build without our
patches. Neither says how to classify a workaround for upstream's behaviour, or
who owns the upstream defect behind it.

## Options considered

**A. Work around upstream's behaviour wherever slaptain can.** Every defect
that hurts a cluster gets a slaptain-side fix, patches included. Rejected:
slaptain takes ownership of defects it cannot fix at their cause, every
workaround has to track upstream's internals, and the product is judged by its
least conventional part. The purge rotation shows the cost.

**B. Document upstream's behaviour and do nothing else.** Rejected as the whole
answer: some mitigations are worth exploring, and slaptain is a research
vehicle as well as a product (ADR-039). Building and measuring a mitigation is
how we produce evidence for an upstream fix.

**C. A reference point, and two axes that follow from it.** Chosen.

## Decision

1. **The reference is a well-run slapd, not a perfect one.** slaptain's
   production claim is that it operates unmodified slapd correctly. Inheriting
   slapd's flaws is within that claim. A flaw of slapd is fixed in slapd: by
   its configuration where a setting exists, upstream otherwise. slaptain does
   not take it over.

2. **Two axes classify everything slaptain offers.**

   - The **binary**: unmodified, or carrying a slaptain patch
     (`spec.images.select.flavour`, ADR-040).
   - The **operator's behaviour**: validated, or experimental (tier 1 and
     tier 2, ADR-039).

   They are not independent: **a feature stands no higher than what it
   requires.** A patched binary is experimental by definition, so a feature
   that needs one is experimental whatever its own evidence. The reverse does
   not hold; a feature on the unmodified binary can be either.

   | | validated | experimental |
   |---|---|---|
   | **unmodified binary** | the conservative flavour | opt-in, labelled |
   | **patched binary** | empty by this rule | opt-in, labelled |

3. **The conservative flavour is the unmodified binary, operated correctly.**
   It is the one meant for production and the one a readiness review looks at.
   The binary is upstream OpenLDAP built with Debian's packaging and none of
   our patches (the default, ADR-040), or Debian's own packages (the `-ol26`
   pair). "Operated correctly" covers what a careful human operator does: a
   safe setting of slapd's own knobs (ADR-045), and the right order of
   interventions (ADR-036). A patch never belongs here.

4. **Inherited behaviour is documented, in one user-facing place.** What it
   is, when it occurs, what it costs, which slapd setting bounds it if one
   exists, and what slaptain does not do about it. A reader who judges
   production readiness then sees a bounded product.

5. **A mitigation of inherited behaviour is experimental and changes no
   ownership.** It is opt-in, off by default, best-effort, labelled wherever we
   offer it (ADR-039 tier 2), and carries its evidence. Its documentation says
   that it reduces the impact of a slapd behaviour and that the fix belongs
   upstream. We may explore mitigations freely; none of them enters the
   production claim.

6. **Upstream issues go upstream.** We report an inherited defect that we can
   reproduce, with the reproduction, in upstream's terms (as
   `docs/ITS-9398-REPRODUCTION.md` does), and track it. A mitigation does not
   replace the report.

## Consequences

- **The purge rotation (ADR-037) is experimental because of what it requires.**
  Its evidence is good; it needs the patched binary for the purge phase, so it
  stands with the patch. It becomes a candidate for the conservative flavour
  when upstream slapd can express the phase. Its documentation leads with
  that. The conservative flavour runs the fleet-wide purge interval and
  documents the stall.

- **The pause freeze is slapd's, and slapd's own setting is the lever.**
  `docs/SLAPD-BEHAVIOUR.md` describes it, and it is tracked for an upstream
  report. `olcWriteTimeout` bounds the wait that holds the pause, and slaptain
  offers it as `SlapdCluster.spec.tuning.writeTimeout`. A live modify of the
  attribute hangs slapd (ADR-024), so it takes the startup-only path: the init
  container sets it at pod start and the change needs a restart (ADR-034,
  amendment of 2026-12-06). slaptain sets no default and recommends no value:
  the timeout is global and also closes a connection to a live consumer, or to
  an ordinary client, that stops reading for longer, so the deployment has to
  size it. Setting it is configuring unmodified slapd, and so belongs to the
  conservative flavour. The operator-side `spec.configWriteGuard`, an
  experimental mitigation that held the operator's own writes, is withdrawn
  (ADR-002, amendment of 2026-12-06): it avoided one trigger where the setting
  removes the cause.

  > Since ADR-056 (2026-12-10) `writeTimeout` converges live: the live-modify
  > hang was this pause freeze (ADR-024 amendment of 2026-12-10).

- **ADR-036's gate is part of the conservative flavour.** It is correct
  operation of unmodified slapd, done with `olcReadOnly`.

- **ADR-045's checkpoint default is part of the conservative flavour.** It is
  configuration.

- **The e2e suite does not leave conditions behind that it created.** A spec
  that builds a lab condition (a cut that turns a peer's departure into a dead
  connection) cleans it up before the next spec, so that nobody reads an
  inherited behaviour as a failure of whatever runs next.

- **`docs/SLAPD-BEHAVIOUR.md` is the one user-facing document** for inherited
  behaviour: what each costs, and whether slaptain configures, documents or
  mitigates it.

## Related

- ADR-039: the operator-behaviour axis. This ADR adds the rule that a feature
  stands no higher than what it requires, and that a mitigation of upstream's
  behaviour is tier 2.
- ADR-040: the binary axis, and the default image without our patches.
- ADR-037: the purge rotation, experimental through its patch.
- ADR-045: a safe configuration of upstream, conservative by this ADR.
- ADR-036: correct operation of unmodified slapd, conservative by this ADR.
- ADR-002: the `cn=config` write guard, tried and withdrawn, and the
  measurement of the write timeout.
- ADR-034, ADR-024: `olcWriteTimeout` as a startup-only setting.
- ADR-030: an earlier encounter with slapd's pause.
