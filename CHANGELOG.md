# Changelog

## 0.1.0 (unreleased)

- Minute collector for GTFS Realtime TripUpdates, VehiclePositions and Alerts, with the realcity
  scheduled-time extension.
- Static timetable lookup from the GTFS zip for trips without a scheduled time.
- SQLite storage of per-minute and exact per-hour statistics; HTTP API; Prometheus metrics.
- Parity tests against the TypeScript collector and the official GTFS Realtime bindings.
