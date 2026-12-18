# Changelog

## 0.1.0 (unreleased)

- Minute collector for GTFS Realtime TripUpdates, VehiclePositions and Alerts, with the realcity
  scheduled-time extension.
- Static timetable lookup from the GTFS zip for trips without a scheduled time.
- SQLite storage of per-minute and exact per-hour statistics; HTTP API; Prometheus metrics.
- Drops delays outside −5 minutes to +3 hours also when the feed itself gives the scheduled time.
- Replaces all route rows of an hour when it is stored, so that after a restart the network row
  stays the sum of the route rows.
- Parity tests against the TypeScript collector and the official GTFS Realtime bindings.
