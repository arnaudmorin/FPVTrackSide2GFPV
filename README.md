# FPVTrackSide2GFPV

`fpvt2gfpv` publishes an FPVTrackside event live on [GFPV Link](https://link.gfpv.fr). It only reads FPVTrackside's web API, so it can run on any laptop on the venue network.

## Setup

**FPVTrackside laptop**: tick *Settings › Web › Auto start HTTP Server* and restart. If other computers can't reach port 8080, run once in an admin prompt `netsh http add urlacl url=http://+:8080/ user=Everyone` and allow port 8080 in the firewall.

**Bridge laptop**: download `fpvt2gfpv` for your system from the [releases](../../releases), start it (double-click on Windows). In the page it opens (http://localhost:8099), enter the FPVTrackside address, the GFPV Link event ID and push token, then **Start publishing**.

## What gets published

Pilots, one class per stage (or per race type), one heat per race with its laps and results, holeshots, rankings (points, or best consecutive laps) and the live race lap by lap (polled every second while a race runs). Elimination stages made with FPVTrackside's Seeder are published as brackets: races not sent yet show as upcoming heats with where each seat comes from, and the stage standings are the ranking. Other bracket races show as plain heats.

## Development

```sh
make            # build
make run        # control page, settings in ./dev-data
make sim        # simulated FPVTrackside on :8080 (SPEED=10 for faster)
make check      # format, vet, test
make release    # binaries in dist/
```

Every push to `main` is built and published as release `v<major>.<minor>.<build>` by `.github/workflows/release.yml`; bump the version in `main.go` to start a new series.
