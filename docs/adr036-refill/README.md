# A refill stopped midway restarts ahead of its own content

`repro.sh` shows, on plain upstream OpenLDAP 2.7.2, what happens when a
multi-provider node that lost its databases is stopped while it refills from
its peers:

- the node restarts with a `contextCSN` that slapd generated, ahead of
  everything it holds, and never receives the entries it is missing that it
  had itself written;
- when its journal has no `syncprov-checkpoint`, the peers delete those entries
  too, and the whole set of nodes ends up short.

Three slapd servers in one container, no fault injection, no race. Only
supported operations: write entries, stop a server, delete a server's database
directories, start a server.

## Setup

```
A, B, C — serverIDs 1, 2, 3, loopback ports 9001-9003.

Each node:
  cn=auth            local, never replicated; holds cn=repl,cn=auth
  cn=accesslog       journal: syncprov, nopresent, reloadhint,
                     syncprov-checkpoint $LOGCKP (default "1 1")
  dc=example,dc=org  syncprov (checkpoint 100 10, sessionlog 5000),
                     accesslog -> cn=accesslog, multiprovider TRUE,
                     delta-syncrepl from the other two, bound as cn=repl,cn=auth
```

The replication identity is not a rootDN, so ACLs apply to it.

1. Write 10,000 entries at B, 500 at A, 500 at C, then `cn=witness` at B.
   Converge: 11,002 entries everywhere (with the suffix).
2. Stop B with SIGTERM. Empty its data and journal directories, keep its
   configuration, set the data database `readonly on`. Start B: it refills
   from A and C.
3. Once B holds `KILL_AT` (2,000) entries, stop it with `SIG`.
4. Start B. Wait for the totals to settle and report.
5. Set B's data database `readonly off`, restart it, report again.

The report gives, per node, the total, the count per serverID (read from
`entryCSN`), whether `cn=witness` is present, and `contextCSN`; then, for A and
C, their replication from B since B's restart (fallbacks to a full refresh,
refresh results by error code, entries deleted as not present on B, deletes
replayed from a peer's journal); B's refusals; and a one-line result per node.

## The mechanism

**Generation.** `syncprov_db_open` (`servers/slapd/overlays/syncprov.c:4106-4146`)
generates a `contextCSN` when the database has a suffix entry and no stored
`contextCSN`: one value, under the server's own serverID, at the current time.
A database with no suffix entry gets none. A refill into an empty database
passes from the second state to the first with its first entry, and nothing
stores a `contextCSN` until the refresh completes. A stop in that window,
SIGTERM or SIGKILL, leaves exactly that state.

**The node loses its own entries.** B's cookie now says serverID 2 is current up
to the restart. A provider skips every entry whose `entryCSN` for that serverID
is at or below the consumer's cookie (`syncprov.c:3043`), so the serverID 2
entries B had not received yet are never sent. A and C hold them; B does not.

**The peers lose them too, when the journal has no checkpoint.** B's journal is
in the same state and gets a generated `contextCSN` as well. A peer's delta
consumer reads B's journal, is told to refresh (`delta-sync lost sync,
switching to REFRESH`), and falls back to a full refresh of B's half-filled
data database. `nonpresent_callback` (`servers/slapd/syncrepl.c:6236`) marks
every local entry not listed by B whose `entryCSN` is at or below B's cookie
for its serverID (`:6285-6291`), and `syncrepl_del_nonpresent` deletes them.
Those deletes are ordinary writes and replicate.

With the journal checkpoint `1 1`, the journal stored the highest serverID 2
`entryCSN` it had received before the stop. Every peer's cookie is newer, B
refuses them (`consumer state is newer than provider`, `syncprov.c:3384`), and
no peer falls back to a full refresh of B. That protection depends on a
checkpoint having been written before the stop.

## The arms

| variable | values | effect |
|---|---|---|
| `ARM` | `base` (default) | as above |
| | `acl` | while B's data database is `readonly on`, its first ACL denies the replication identity; the journal keeps its grant |
| | `marker` | `acl`, and a refill interrupted while `readonly on` is discarded at restart: data and journal are emptied again before slapd starts (a marker file in the data directory, written before the refill, kept until B is writable) |
| `SIG` | `TERM` (default), `KILL` | how B is stopped in step 3 |
| `LOGCKP` | `"1 1"` (default), `""` | `syncprov-checkpoint` on the journal; empty = none, upstream's default |
| `N`, `KILL_AT` | 10000, 2000 | entries written at B; where B is stopped |
| `KILL_AT_WAIT` | 180 | seconds to wait for `KILL_AT`; B is stopped then anyway, and the output says so with the count reached |
| `LOGDIR` | unset | copy `A.log`, `B.log`, `C.log` (slapd `-d 16384`) there |
| `IMAGE` | `localhost/repro/slapd-plain-upstream:2.7.2` | the container image |

```sh
ARM=base   SIG=KILL            ./repro.sh   # B short, witness missing; peers intact
ARM=base   SIG=KILL LOGCKP=""  ./repro.sh   # every node short
ARM=acl    SIG=KILL LOGCKP=""  ./repro.sh   # B short; peers intact
ARM=marker SIG=KILL            ./repro.sh   # complete
```

A run takes three to five minutes. Runs in parallel are independent: each is
its own container.

## Results

Measured with this script, 2.7.2, `N=10000`:

| arm | journal checkpoint | stop | runs | B after restart | A and C |
|---|---|---|---|---|---|
| `base` | `1 1` | TERM | 2 | 3,004 of 11,002, witness missing | intact; B refused them (`err=53`) |
| `base` | `1 1` | KILL | 2 | 3,002-3,008 of 11,002, witness missing | intact |
| `acl` | `1 1` | TERM | 1 | 3,004 of 11,002, witness missing | intact |
| `marker` | `1 1` | TERM, KILL | 6 | complete, witness present | intact |
| `base` | none | KILL | 3 | 3,002-3,003 | about 8,000 deleted on each; every node at 3,002-3,003 |
| `acl` | none | KILL | 3 | 3,001-3,004 | intact; the full refresh got `err=32` (`noSuchObject`) |

B's count stays where the restart left it after it is made writable: nothing
it is missing is ever sent again. Its counts per serverID show the loss is
serverID 2 only (about 2,000 of 10,001).

What each arm shows:

- **`base`, checkpoint `1 1`**: a refill stopped midway leaves the node short
  of its own entries, permanently and with no error anywhere. B's `contextCSN`
  for serverID 2 is the generated value, ahead of A's and C's, so a comparison
  of `contextCSN` reads B as current.
- **`base`, no checkpoint**: the same stop deletes those entries from every
  node. All three end with the same `contextCSN`, B's generated value for
  serverID 2 included.
- **`acl`, no checkpoint**: a node that answers a full refresh with an error
  instead of its partial content keeps the peers intact. It does not help the
  node itself.
- **`marker`**: a refill that restarts from empty, and so with no generated
  `contextCSN`, completes.

Sample output: `sample-run.log` (`ARM=base SIG=KILL LOGCKP=""`).

## The image

`Containerfile` builds plain upstream OpenLDAP from the release tarball, with
no patches, into a Debian trixie image with the client tools and Debian's
schema and module paths. Fetch the tarball next to it first; the build checks
its sha256:

```sh
cd docs/adr036-refill
curl -fLO https://www.openldap.org/software/download/OpenLDAP/openldap-release/openldap-2.7.2.tgz
podman build -t localhost/repro/slapd-plain-upstream:2.7.2 .
```

Any image with OpenLDAP 2.7 built with `--enable-modules` (back-mdb, syncprov
and accesslog as modules), the LDAP client tools and bash works; pass it as
`IMAGE=`. To run on a host instead, set `REPRO_ON_HOST=1` and point `SCHEMA`,
`MODPATH` and `SRV` at that host's schema directory, module directory and a
scratch directory.
