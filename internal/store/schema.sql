-- Times are Unix seconds (UTC) of the start of the minute or hour.
CREATE TABLE IF NOT EXISTS fetch_log (
  id          INTEGER PRIMARY KEY,
  fetched_at  INTEGER NOT NULL,
  feed        TEXT    NOT NULL,
  status      INTEGER,
  feed_ts     INTEGER,
  bytes       INTEGER,
  outcome     TEXT    NOT NULL,
  error       TEXT,
  duration_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS fetch_log_at ON fetch_log (fetched_at);

CREATE TABLE IF NOT EXISTS line_minute (
  minute INTEGER NOT NULL,
  route  TEXT    NOT NULL,
  n      INTEGER NOT NULL,
  avg    INTEGER NOT NULL,
  med    INTEGER NOT NULL,
  p90    INTEGER NOT NULL,
  max    INTEGER NOT NULL,
  late   INTEGER NOT NULL,
  veh    INTEGER NOT NULL,
  res    INTEGER NOT NULL,
  PRIMARY KEY (minute, route)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS line_hour (
  hour            INTEGER NOT NULL,
  route           TEXT    NOT NULL,
  n               INTEGER NOT NULL,
  avg             INTEGER NOT NULL,
  med             INTEGER NOT NULL,
  p90             INTEGER NOT NULL,
  max             INTEGER NOT NULL,
  late            INTEGER NOT NULL,
  res             INTEGER NOT NULL,
  vehicle_minutes INTEGER NOT NULL,
  stops           TEXT,
  PRIMARY KEY (hour, route)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS line_hour_route ON line_hour (route, hour);

CREATE TABLE IF NOT EXISTS network_hour (
  hour    INTEGER PRIMARY KEY,
  minutes INTEGER NOT NULL,
  n       INTEGER NOT NULL,
  avg     INTEGER NOT NULL,
  med     INTEGER NOT NULL,
  p90     INTEGER NOT NULL,
  max     INTEGER NOT NULL,
  late    INTEGER NOT NULL
);
