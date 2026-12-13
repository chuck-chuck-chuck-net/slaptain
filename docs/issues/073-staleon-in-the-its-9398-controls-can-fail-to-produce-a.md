---
id: 73
title: "`stale_on()` in the ITS#9398 controls can fail to produce a number"
state: open
labels: []
created: 2026-10-23
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #73 `stale_on()` in the ITS#9398 controls can fail to produce a number

Found 2026-10-23 while reading the control logs properly.

`docs/its9398/controls.sh` ends each run by reporting a storm rate:

```
stale_on() { grep -ac 'err=4096' "$SRV/$1.slapd.log" 2>/dev/null; true; }
...
n0=$(stale_on A); sleep 10; n1=$(stale_on A)
echo "err=4096: $n0 -> $n1 => $(( (n1-n0)/10 ))/s"
```

In `control-sigterm.log` this produced a shell arithmetic error instead of a
rate — bash echoed a two-line expression back, so one of `n0`/`n1` held
something other than a single integer. The cause is **undetermined**; the same
code produced clean numbers in the other three arms, and guessing at it from
the log alone would be inventing a mechanism.

**Why it matters more than a shell bug.** That arm is the row in the
reproduction document's §"Controls" table asserting a clean `SIGTERM`. Its
verdict happens to be right on other evidence — the on-disk CSN state after the
clean stop, and a successful write replicating afterwards — but the number the
table implies does not exist. A missing reading and a zero reading print
identically here, which is the `CLAUDE.md` "reading that cannot be
distinguished from absence" class in the instrument we would cite upstream.

**Fix:** make `stale_on` emit exactly one integer unconditionally and guard the
arithmetic, so a broken reading fails loudly instead of silently becoming a
verdict. Re-run all four arms afterwards, because none of their storm numbers
has been produced by a checked instrument.
