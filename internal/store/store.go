// Package store keeps fetch logs and delay statistics in SQLite.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // database/sql driver "sqlite"

	"github.com/bozsikarmand/gtfsrt-delays/internal/agg"
	"github.com/bozsikarmand/gtfsrt-delays/internal/feed"
)

//go:embed schema.sql
var schema string

// Retention periods.
const (
	MinuteRetention = 48 * time.Hour
	FetchRetention  = 30 * 24 * time.Hour
)

// Store wraps the database.
type Store struct{ db *sql.DB }

// Open opens or creates the database at path (":memory:" for tests).
func Open(ctx context.Context, path string) (*Store, error) {
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		db.SetMaxOpenConns(1) // each connection would get its own database
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping checks the database.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// SaveMinute writes the fetch results and per-route statistics of one minute in
// a single transaction.
func (s *Store) SaveMinute(ctx context.Context, minute time.Time, fetches []feed.Result, lines map[string]agg.Stats) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	for _, f := range fetches {
		var errText any
		if f.Err != nil {
			errText = f.Err.Error()
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO fetch_log (fetched_at, feed, status, feed_ts, bytes, outcome, error, duration_ms)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			minute.Unix(), f.Feed, nullInt(f.Status), nullInt(int(f.FeedTS)), nullInt(f.Bytes), f.Outcome, errText,
			f.Duration.Milliseconds()); err != nil {
			return err
		}
	}
	stmt, err := tx.PrepareContext(ctx,
		`INSERT OR REPLACE INTO line_minute (minute, route, n, avg, med, p90, max, late, veh, res)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for route, st := range lines {
		if _, err := stmt.ExecContext(ctx, minute.Unix(), route, st.N, st.Avg, st.Med, st.P90, st.Max, st.Late, st.Veh, st.Res); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SaveHour writes an hour and replaces everything stored for it, so that the
// network row is always the sum of the route rows, also after a restart.
func (s *Store) SaveHour(ctx context.Context, h agg.HourResult) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	hour := h.Start.Unix()
	if _, err := tx.ExecContext(ctx, `DELETE FROM line_hour WHERE hour = ?`, hour); err != nil {
		return err
	}
	for route, l := range h.Lines {
		var stops any
		if len(l.Stops) > 0 {
			b, err := json.Marshal(l.Stops)
			if err != nil {
				return err
			}
			stops = string(b)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO line_hour (hour, route, n, avg, med, p90, max, late, res, vehicle_minutes, stops)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			hour, route, l.N, l.Avg, l.Med, l.P90, l.Max, l.Late, l.Res, l.VehicleMinutes, stops); err != nil {
			return err
		}
	}
	n := h.Network
	if _, err := tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO network_hour (hour, minutes, n, avg, med, p90, max, late) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		hour, h.Minutes, n.N, n.Avg, n.Med, n.P90, n.Max, n.Late); err != nil {
		return err
	}
	return tx.Commit()
}

// Prune deletes minute rows and fetch logs past their retention.
func (s *Store) Prune(ctx context.Context, now time.Time) (int64, error) {
	var total int64
	for _, q := range []struct {
		sql    string
		before time.Time
	}{
		{`DELETE FROM line_minute WHERE minute < ?`, now.Add(-MinuteRetention)},
		{`DELETE FROM fetch_log WHERE fetched_at < ?`, now.Add(-FetchRetention)},
	} {
		r, err := s.db.ExecContext(ctx, q.sql, q.before.Unix())
		if err != nil {
			return total, err
		}
		n, _ := r.RowsAffected()
		total += n
	}
	return total, nil
}

// RouteStats is a row of per-route statistics.
type RouteStats struct {
	Time  time.Time `json:"time"`
	Route string    `json:"route"`
	agg.Stats
	VehicleMinutes int            `json:"vehicle_minutes,omitempty"`
	Stops          []agg.StopStat `json:"stops,omitempty"`
}

// LatestMinute returns the statistics of the newest stored minute.
func (s *Store) LatestMinute(ctx context.Context) (time.Time, []RouteStats, error) {
	var m sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(minute) FROM line_minute`).Scan(&m); err != nil {
		return time.Time{}, nil, err
	}
	if !m.Valid {
		return time.Time{}, nil, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT minute, route, n, avg, med, p90, max, late, veh, res FROM line_minute WHERE minute = ? ORDER BY route`, m.Int64)
	if err != nil {
		return time.Time{}, nil, err
	}
	defer rows.Close()
	var out []RouteStats
	for rows.Next() {
		var r RouteStats
		var t int64
		if err := rows.Scan(&t, &r.Route, &r.N, &r.Avg, &r.Med, &r.P90, &r.Max, &r.Late, &r.Veh, &r.Res); err != nil {
			return time.Time{}, nil, err
		}
		r.Time = time.Unix(t, 0).UTC()
		out = append(out, r)
	}
	return time.Unix(m.Int64, 0).UTC(), out, rows.Err()
}

// RouteHours returns a route's hourly statistics in [from, to).
func (s *Store) RouteHours(ctx context.Context, route string, from, to time.Time) ([]RouteStats, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT hour, route, n, avg, med, p90, max, late, res, vehicle_minutes, stops
		 FROM line_hour WHERE route = ? AND hour >= ? AND hour < ? ORDER BY hour`, route, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RouteStats
	for rows.Next() {
		var r RouteStats
		var t int64
		var stops sql.NullString
		if err := rows.Scan(&t, &r.Route, &r.N, &r.Avg, &r.Med, &r.P90, &r.Max, &r.Late, &r.Res, &r.VehicleMinutes, &stops); err != nil {
			return nil, err
		}
		if stops.Valid {
			if err := json.Unmarshal([]byte(stops.String), &r.Stops); err != nil {
				return nil, err
			}
		}
		r.Time = time.Unix(t, 0).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// NetworkHour is a row of network-wide hourly statistics.
type NetworkHour struct {
	Time    time.Time `json:"time"`
	Minutes int       `json:"minutes"`
	agg.Stats
}

// NetworkHours returns the network statistics in [from, to).
func (s *Store) NetworkHours(ctx context.Context, from, to time.Time) ([]NetworkHour, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT hour, minutes, n, avg, med, p90, max, late FROM network_hour WHERE hour >= ? AND hour < ? ORDER BY hour`,
		from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NetworkHour
	for rows.Next() {
		var r NetworkHour
		var t int64
		if err := rows.Scan(&t, &r.Minutes, &r.N, &r.Avg, &r.Med, &r.P90, &r.Max, &r.Late); err != nil {
			return nil, err
		}
		r.Time = time.Unix(t, 0).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// FetchCounts returns the number of fetches per outcome since t.
func (s *Store) FetchCounts(ctx context.Context, since time.Time) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT outcome, COUNT(*) FROM fetch_log WHERE fetched_at >= ? GROUP BY outcome`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

func nullInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}
