---
id: 72
title: "Is the purge a NECESSARY step into the ITS#9398 fatal state, or only a sufficient one?"
state: closed
closed: 2026-10-23
resolution: "ANSWERED (2026-10-23): only sufficient, and not even the usual route"
labels: []
created: 2026-10-22
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #72 Is the purge a NECESSARY step into the ITS#9398 fatal state, or only a sufficient one?

Two measurements, taken by two lines of work three weeks apart, disagree. Both
are sound for what they tested; neither tested the other's claim.

**The podman repro says the purge is the trigger** (2026-10-04,
`docs/ITS-9398-REPRODUCTION.md`, "The slapcat test"). Read off disk, a purge
sweep advanced `minCSN` to a new write while on-disk `contextCSN` stayed where
it was — so the purge is not a checkpoint in disguise, it is what drives
`minCSN` *past* the durable `contextCSN`. It is step 2 of a four-step recipe
(a serverID new to the log DB since the last `contextCSN` persist; a purge
sweep persisting `minCSN` with it; an unclean stop; restart) that was then
executed deliberately and produced the fatal shape on demand, with a repair
that cleared it.

**The mesh run says the purge was not involved** (2026-10-19, recorded on the
purge-rotation branch). The storm reproduced twice on a three-site mesh — 2473
and 9237 stale-cookie lines — where the oldest journal entry on the affected
pod was the pod's own birth. With a 2 d/7 d retention on a one-hour-old
cluster **the purge had never deleted a single entry**, and the storm appeared
identically with the purge rotation on and with a plain fleet-wide interval.

**These are compatible only if a purge sweep that deletes nothing still writes
`minCSN`** — or if there is a second route into the fatal state that needs no
purge at all. Nobody has checked which.

**A third data point, 2026-10-22**, from the v0.4.0 release validation: the
storm appeared again on a three-site mesh (9358 lines on one pod), and on that
pod the journal's oldest surviving entry was `20261022071312Z` while the pod
itself started at `07:33:26Z` — the log reaches back *past the pod's own birth*,
on a cluster under an hour old with a 48h retention. Nothing had been deleted,
and no scheduled sweep could have run: the interval was 18h under the rotation
and 24h while it was refused. Whether a sweep *ran* without deleting is still
unmeasured — a log-level check for it was attempted and thrown out as unsound.

That makes three independent runs in which the storm appeared with the purge
having deleted nothing, which puts real weight on a sentence in
`docs/ITS-9398-REPRODUCTION.md`: *"The exposure is not continuous. It is tied
to purge sweeps… That moves the 'how do we avoid this' question away from
'checkpoint the log DB' and toward the purge interval."* If the exposure is not
tied to sweeps, that pivot loses its basis, and the mitigation question moves
back to the log DB — which is where the same document notes nobody configures a
checkpoint: not upstream's guide, not `slapo-accesslog(5)`, not Symas, and not
upstream's own regression fixtures.

**The configuration is confirmed susceptible by construction.** On the validated
fixture the syncprov overlay on both accesslog databases is bare — no
`olcSpCheckpoint`, no session log — while `syncprovCheckpoint: 500 15` lands on
the *data* databases, and `syncprovSessionlogSource` is unset. A log DB's
`contextCSN` is therefore written only on clean shutdown, which is the
precondition exactly. The two databases that stormed were those two bare log
DBs.

That is exactly the branch's own Open question 4, still unanswered: *"Does
`logpurge` reopen the window on a steady-state server? The purge path advances
`minCSN` on disk with a real `be_modify` on its own timer
(`accesslog.c:656-684`, `:760-787`), with no corresponding `contextCSN` write…
Read from source; not measured."* The first half is answerable from source
alone and cheaply — does the sweep reach the `be_modify` when its delete set is
empty?

**Why it matters now.** ADR-037 ships a feature whose entire subject is when
the purge runs. If the purge reopens the exposure window on every cycle, the
rotation's slot length is also a storm-exposure knob and the ADR does not say
so. If it does not, the four-step recipe needs a different step 2 and the
reproduction document overstates the purge's role.

**Also needs narrowing when the purge branch merges**: its `CLAUDE.md` line
says the 2026-10-19 run "established what the purge has to do with it:
**nothing**". That is stronger than the evidence — what was established is that
the storm does not require the purge to have *deleted* anything, and that it is
indifferent to rotation. Say that instead.

---

## Answered 2026-10-23, from source, and the two measurements never disagreed

**A sweep that deletes nothing writes nothing.** `log_old_lookup` is the
per-entry search callback; it may set `pd->mincsn_updated`, and it
*unconditionally* appends the DN and increments `pd->used` from the same
matching entry (`accesslog.c:679-691`). Both the `minCSN` `be_modify` and the
deletes sit inside `if ( pd.used )` (`:752`). So `mincsn_updated` can only be
set by a callback invocation that also incremented `pd.used`, and
`pd.used == 0` means the sweep does nothing at all. The hypothesis this entry
was built on is **false**.

**The second route exists and is in the same file.** `accesslog_response` has
its own `minCSN` writer, entirely outside the purge (`accesslog.c:2113-2159`;
2.6.10 `:1983`): any logged write whose CSN carries a serverID not already in
the `minCSN` set triggers an `LDAP_MOD_ADD` of `minCSN` against the log DB's
suffix entry. That is step 1 of the four-step recipe — "a serverID new to this
log DB" — persisting `minCSN` by itself, with no sweep. The path is present in
**both 2.6.10 and 2.7.1**, which matches the storm reproducing on both lines
and on a build carrying none of our patches.

So the two measurements were never in conflict. The podman repro used a sweep
because it had one; the mesh runs reached the same state by the ordinary write
path. The asymmetry worth keeping: `minCSN` is written *before* the deletes
(`:760-785`, deletes `:787`), so a sweep that matched entries and then failed
every delete still persisted `minCSN` — but it must have matched.

**Confirmed independently by the controls, which nobody had read this way.**
All three `docs/its9398/control-*.log` arms run `logpurge 07+00:00 01+00:00`
over a run of under a minute, so no sweep could fire. `control-sigterm.log`
shows the window wide open at step 1, before anything is stopped: on-disk
`contextCSN` **empty**, on-disk `minCSN` already carrying both serverIDs.
`control-checkpoint-100-5.log` shows disk `minCSN` `001 002` against disk
`contextCSN` `001`, then 1473/s after a `SIGKILL`, with the server naming the
culprit — `mincsn=…#002#…`, exactly the serverID present in one and absent
from the other.

**Consequences, all written up in `docs/ITS-9398-REPRODUCTION.md`:**

- the four-step recipe's step 2 no longer requires a sweep;
- §"Two consequences" is reversed — the exposure is continuous from the first
  write of a new serverID, not tied to sweeps — and the pivot it performed away
  from "checkpoint the log DB" has no basis. §"Controls" in the same document
  already said this and was never reconciled with the front of it;
- the mitigation question returns to the log DB's `syncprov-checkpoint`, which
  is where upstream's own `ITS#9580 FIXME` puts it (`accesslog.c:2076-2082`:
  *"Right now we depend on syncprov's checkpoint to clean up after."*);
- **ADR-037's purge-staggering half was never a lever on ITS#9398**, and the
  `CLAUDE.md` line above should be narrowed to say so rather than to claim the
  purge has nothing to do with it;
- `syncprov-checkpoint 1 1` wins by **ordering**, not by a narrower race: the
  log entry is added before `minCSN` is modified, so with `si_chkops = 1` the
  checkpoint fires on that operation (`syncprov.c:2607`, `:2615`) and persists
  `contextCSN` first. Read from source — neither control attempts a kill inside
  the window — and its cost on a write-heavy log DB is unmeasured. That is now
  open question 5 in the reproduction document, and the next thing worth
  measuring.
