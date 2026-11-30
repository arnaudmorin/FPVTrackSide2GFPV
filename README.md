# FPVTrackSide2GFPV

`fpvt2gfpv` publishes an [FPVTrackside](https://github.com/FPVTrackside) event live on [GFPV Link](https://link.gfpv.fr), the same way the RotorHazard plugin of [RotorHazard-GFPV-Link](../RotorHazard-GFPV-Link) does for RotorHazard. Pilots follow the current race, their next heat and frequency, and the rankings on their phone.

It is one standalone program. It only **reads** FPVTrackside's REST API, so it can run on another laptop: FPVTrackside needs no plugin and doesn't know it's there.

```
FPVTrackside laptop                 bridge laptop                     internet
┌──────────────────┐  GET /api/v1/  ┌───────────┐  PUT /api/v2/…    ┌────────────────┐
│ FPVTrackside     │◄───────────────│ fpvt2gfpv │──────────────────►│ link.gfpv.fr   │
│ web server :8080 │   meeting      └───────────┘  snapshot         └────────────────┘
└──────────────────┘  every 3 s                    only on change
```

## On the FPVTrackside laptop (once)

1. **Settings › Web › Auto start HTTP Server**: tick it, then restart FPVTrackside.
2. Let other computers reach it. FPVTrackside first tries to listen on all network interfaces and, if Windows refuses, quietly falls back to `localhost` only. Either run FPVTrackside once as administrator, or reserve the address once in an administrator prompt:
   ```
   netsh http add urlacl url=http://+:8080/ user=Everyone
   ```
   and allow TCP port 8080 in the Windows firewall.
3. Check from the bridge laptop: `http://<fpvtrackside-laptop>:8080/api/v1/` should answer.

Nothing else: reading the API needs no user or key.

## On the bridge laptop

1. Create the race day in the GFPV Link admin (`https://link.gfpv.fr/admin`) to get an **Event ID** and a **push token**.
2. Run:
   ```sh
   # Linux / macOS
   GFPV_TOKEN=<push token> ./fpvt2gfpv -fpvt http://192.168.1.20:8080 -event <event id>
   ```
   ```bat
   rem Windows
   set GFPV_TOKEN=<push token>
   fpvt2gfpv.exe -fpvt http://192.168.1.20:8080 -event <event id>
   ```
   (`-token` works too, but the environment variable keeps the token out of the process list.)

It logs one line per publication and one line per problem (FPVTrackside unreachable, token refused…), then keeps going until Ctrl+C. Try `-dry-run` to see the JSON it would publish, without a token.

| Option | Default | |
|---|---|---|
| `-fpvt` | `http://localhost:8080` (env `FPVT_URL`) | FPVTrackside web server |
| `-event` | env `GFPV_EVENT` | GFPV Link event ID |
| `-token` | env `GFPV_TOKEN` | push token |
| `-server` | `https://link.gfpv.fr` (env `GFPV_SERVER`) | GFPV Link server |
| `-interval` | `3s` | how often FPVTrackside is read (at least 1s) |
| `-names` | off | also publish first and last names (otherwise callsigns only) |
| `-state` | `fpvt2gfpv-<event>.json` | file keeping the published ids (see below) |
| `-rebind` | off | publish the event open in FPVTrackside although this race day showed another one |
| `-once` | off | publish once and exit |
| `-dry-run` | off | print the snapshot instead of publishing it |

## What gets published

| FPVTrackside | GFPV Link |
|---|---|
| Pilot | Pilot (callsign = FPVTrackside name) |
| Stage, or race type for rounds outside a stage (*Time trial*, *Races*, …) | Class |
| Race (its line-up and channels) | Heat, node = the channel's position in the event's channel list |
| Started race (laps and results) | Race of that heat, holeshot and invalid laps removed |
| Selected race and race-director state | Live (`idle` / `staging` / `racing` / `done`) |

Class rankings:
- **Race** rounds that award points: total points of finished races.
- Otherwise: best *N* consecutive laps in one race, *N* = the event's PB laps (fastest lap when it is 1).
- Practice pilots are left out, as in FPVTrackside.

Time trial and race classes are *qualifiers*; practice, freestyle and the like are *other*. Bracket races (Winners/Losers…) are published as *other* for now: the meeting doesn't say which race feeds which, and GFPV Link draws brackets from that.

**Ids.** GFPV Link wants integer ids, FPVTrackside has GUIDs. The bridge numbers objects in the order it first sees them and keeps the numbers in the state file, so a restart publishes the same ids. Keep the file for the whole race day.

**One event per race day.** Each publication is a full snapshot that replaces what is online. The state file therefore remembers which FPVTrackside event it publishes, and the bridge refuses to publish another one (say, a practice event opened by mistake) until FPVTrackside has the right event open again, or you restart it with `-rebind`.

**Traffic.** A snapshot is sent only when what would be published changed, plus once at start. If GFPV Link can't be reached it retries with backoff (up to a minute); a refused token, an unknown or locked event is retried every minute so it recovers once fixed in the admin.

## Development

```sh
go test ./...
go run . -fpvt http://localhost:8080 -dry-run -once
scripts/release.sh          # binaries for Windows, Linux and macOS in dist/
```

To try it without a race laptop, run FPVTrackside's `ApiSandbox` (a demo event on `http://localhost:8080`) and point `-fpvt` at it. `internal/bridge/testdata/meeting.json` is a hand-made `/api/v1/meeting` answer used by the tests.

Code: `internal/fpvt` reads FPVTrackside, `internal/gfpv` speaks GFPV Link protocol v2 (`docs/protocol.md` in RotorHazard-GFPV-Link), `internal/bridge` maps one to the other and runs the polling loop.
