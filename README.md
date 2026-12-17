# gtfsrt-delays

[![CI](https://github.com/bozsikarmand/gtfsrt-delays/actions/workflows/ci.yml/badge.svg)](https://github.com/bozsikarmand/gtfsrt-delays/actions/workflows/ci.yml)

[Magyar változat](README.hu.md)

A Go service that downloads GTFS Realtime feeds every minute and records how late each route
runs. It stores per-minute and per-hour statistics in SQLite and serves them over HTTP, with
Prometheus metrics. It is a port of the collector of
[budapest-transit-delays-v3](https://github.com/bozsikarmand/budapest-transit-delays-v3), which
runs as a Cloudflare Worker; tests check that both give the same numbers on the same feeds.

```bash
docker build -t gtfsrt-delays .
docker run -p 8080:8080 -v gtfsrt:/data -e GTFSRT_API_KEY=... \
  -e GTFSRT_TRIP_UPDATES_URL='https://go.bkk.hu/api/query/v1/ws/gtfs-rt/full/TripUpdates.pb?key={key}' \
  -e GTFSRT_STATIC_URL=https://go.bkk.hu/api/static/v1/public-gtfs/budapest_gtfs.zip \
  gtfsrt-delays
```

## Requirements

- Go 1.27.5 or later (see `go.mod`)
- Python 3, for the fixture server in the demo below
- Node.js 22+, only for the parity tests in `tools/parity`

## Try it without an API key

The committed fixtures (four Budapest routes) can stand in for the live feeds:

```bash
go build -o gtfsrt-delays ./cmd/gtfsrt-delays
python3 -m http.server 8765 --directory testdata/rt &
./gtfsrt-delays -db demo.db -static testdata/gtfs-mini \
  -trip-updates http://localhost:8765/trip_updates.pb \
  -vehicle-positions http://localhost:8765/vehicle_positions.pb \
  -alerts http://localhost:8765/alerts.pb
```

The first minute is stored at the next full minute; then `curl localhost:8080/api/v1/now` lists
the four routes, two delays of each worked out from the timetable. Later minutes see the same
feed timestamps and are logged as duplicates.

## Why a port

The Worker runs on the Cloudflare free tier: 10 ms of CPU per run, no memory between runs, and
a daily write budget. Those limits shaped its design: it samples large feeds, splits the
timetable lookup into a second step, and builds hourly percentiles from per-minute ones. A
long-running process has none of these limits, so the Go version:

- decodes every entity of every feed, without sampling;
- works out the delay of trips without a scheduled time in the same minute, from the GTFS zip
  itself instead of a prebuilt binary artifact;
- keeps the current hour's observations in memory, so hourly median and p90 are exact;
- computes the start of a service day as GTFS defines it (noon minus 12 hours), which differs
  from midnight on the two days of a daylight saving change.

## How it works

Every minute, at the start of the minute:

1. The three feeds (TripUpdates, VehiclePositions, Alerts) are downloaded in parallel. A feed
   whose header timestamp is not newer than the last one is logged as a duplicate and skipped.
2. A one-pass decoder reads only the fields the statistics need. A vehicle's delay is the
   median, over its stops, of estimated minus scheduled departure. Budapest sends the scheduled
   time in the realcity extension (field 1006), not in the `delay` field.
3. Trips without any scheduled time (most of them in Budapest) are looked up in the static
   timetable by trip and stop sequence. Delays outside −5 minutes to +3 hours are dropped.
4. Per-route statistics (n, average, median, p90, maximum, vehicles at least 5 minutes late,
   vehicles seen) and the fetch log are written in one transaction.
5. When the hour changes, the hour's statistics and the top 30 stops per route by summed delay
   are written. The running hour is also written every 5 minutes.

The static timetable is reloaded every day at 03:00 local time, for yesterday, today and
tomorrow (trips after midnight belong to the previous service day). Minute rows are kept for
48 hours, fetch logs for 30 days, hourly rows indefinitely.

## Configuration

Every flag has an environment variable.

| Flag | Variable | Default | |
|---|---|---|---|
| `-trip-updates` | `GTFSRT_TRIP_UPDATES_URL` | | feed URL; `{key}` is replaced by `GTFSRT_API_KEY` |
| `-vehicle-positions` | `GTFSRT_VEHICLE_POSITIONS_URL` | | |
| `-alerts` | `GTFSRT_ALERTS_URL` | | |
| `-static` | `GTFSRT_STATIC_URL` | | GTFS zip URL, local zip or directory; without it, trips without a scheduled time are skipped |
| `-db` | `GTFSRT_DB` | `gtfsrt.db` | |
| `-listen` | `GTFSRT_LISTEN` | `:8080` | empty disables the API |
| `-tz` | `GTFSRT_TZ` | `Europe/Budapest` | agency time zone |
| `-lang` | `GTFSRT_LANG` | `hu` | preferred alert language |
| `-once` | | | process one minute and exit |

The API key is never logged: transport errors are stripped of the URL, and the key is removed
from any error text.

## API

| Endpoint | |
|---|---|
| `GET /api/v1/now` | the last stored minute, per route |
| `GET /api/v1/routes/{route}/hours?date=YYYY-MM-DD` | a route's hours on a local day (or `from` and `to` in RFC 3339, at most 31 days) |
| `GET /api/v1/network/hours?date=YYYY-MM-DD` | network-wide hours, with the number of minutes behind each |
| `GET /api/v1/alerts` | the alerts of the last minute |
| `GET /healthz` | 503 when the database is down or the last minute is older than 5 minutes |
| `GET /metrics` | Prometheus: fetches by outcome, fetch and minute durations, feed sizes, observations by source, timetable lookups, skipped entities |

Delays are in seconds.

## Tests

- **Parity with the TypeScript collector.** [`tools/parity/golden.mts`](tools/parity/golden.mts)
  runs the Worker's decoder, aggregator and timetable resolver on the same feeds and writes their
  output; the Go test compares every route's statistics, the stop lists, the trips waiting for
  the timetable, their resolved delays and the alerts. It passes on the committed fixtures and on
  a full Budapest snapshot (4.9 MB, 5252 trip updates, 251 routes, 2980 trips resolved from the
  timetable). The resolver comparison also checks the Go lookup, which reads the GTFS text
  files, against the Worker's binary artifact built from the same files.
- **Against the official bindings.** The fixtures (and, with `GTFSRT_PARITY_DIR`, the full
  snapshot) are decoded with the generated GTFS Realtime Go bindings, and every field the decoder
  reads is compared, including delays recomputed from the extension's raw bytes.
- **Fuzzing** of the decoder (30 seconds in CI), race detector, staticcheck, govulncheck.
- End-to-end tests run the minute loop against a local HTTP server that serves the fixtures,
  then query the API.

Coverage of `internal/...` is about 82%.

## Performance

Decoding the full 4.9 MB TripUpdates snapshot (`go test -bench`, one core of a desktop CPU):

| | Time | Memory | Allocations |
|---|---|---|---|
| this decoder | 20–23 ms | 1.3 MB | 43,000 |
| generated bindings (`proto.Unmarshal`) | 69 ms | 46.7 MB | 1,380,000 |

The decoder reads fields in place and copies only the strings it keeps. A live minute against
the Budapest feeds (download, decode, timetable lookup, write) took 240 ms, most of it the
download. Memory peaks at about 200 MB while the 69 MB timetable zip is loaded.

## Limitations

- One process and one SQLite file; there is no clustering.
- After a restart, the running hour is rebuilt from the minutes seen since; `minutes` in the
  network hours shows how many minutes an hour is based on.
- A trip's delay is one number per minute (the median over its stops), as in the Worker.
- Stop lists are built from each minute's top 15 stops per route, so the hourly list is exact
  only for stops that reach a minute's top 15.

## Development

```bash
go test -race ./...
GTFSRT_PARITY_DIR=/path/to/snapshot go test ./internal/...   # full-size parity and bindings checks
go test ./internal/gtfsrt/ -run '^$' -bench .
```

## Licence

Code: MIT. The feeds and timetable in [`testdata/`](testdata) are BKK open data, CC BY 4.0,
reduced to four routes.

Built with Claude Code. I designed the port and reviewed every change.
