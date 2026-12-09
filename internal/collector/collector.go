// Package collector runs the minute loop: download the feeds, decode them, work out
// missing delays from the static timetable, and store per-route statistics.
package collector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bozsikarmand/gtfsrt-delays/internal/agg"
	"github.com/bozsikarmand/gtfsrt-delays/internal/feed"
	"github.com/bozsikarmand/gtfsrt-delays/internal/gtfsrt"
	"github.com/bozsikarmand/gtfsrt-delays/internal/static"
	"github.com/bozsikarmand/gtfsrt-delays/internal/store"
)

// Feed names.
const (
	TripUpdates      = "trip_updates"
	VehiclePositions = "vehicle_positions"
	Alerts           = "alerts"
)

// Config configures a collector.
type Config struct {
	Feeds     map[string]string // feed name -> URL; missing feeds are skipped
	StaticURL string            // GTFS zip; empty disables the static lookup
	Location  *time.Location
	Language  string
}

// Collector holds the state that lives between minutes.
type Collector struct {
	cfg     Config
	fetcher *feed.Fetcher
	store   *store.Store
	metrics *Metrics
	log     *slog.Logger

	static atomic.Pointer[static.Index]
	alerts atomic.Pointer[[]gtfsrt.Alert]
	last   atomic.Int64 // unix seconds of the last stored minute

	mu   sync.Mutex
	hour *agg.Hour
}

// New returns a collector.
func New(cfg Config, f *feed.Fetcher, st *store.Store, m *Metrics, log *slog.Logger) *Collector {
	if cfg.Location == nil {
		cfg.Location = time.UTC
	}
	return &Collector{cfg: cfg, fetcher: f, store: st, metrics: m, log: log}
}

// SetStatic replaces the static timetable index.
func (c *Collector) SetStatic(ix *static.Index) {
	c.static.Store(ix)
	if ix != nil {
		c.metrics.StaticTrips.Set(float64(ix.Trips()))
	}
}

// LastMinute returns the start of the last stored minute (zero if none).
func (c *Collector) LastMinute() time.Time {
	if t := c.last.Load(); t != 0 {
		return time.Unix(t, 0).UTC()
	}
	return time.Time{}
}

// Alerts returns the alerts of the last minute that had an alerts feed.
func (c *Collector) Alerts() []gtfsrt.Alert {
	if a := c.alerts.Load(); a != nil {
		return *a
	}
	return nil
}

// Tick processes one minute.
func (c *Collector) Tick(ctx context.Context, minute time.Time) error {
	started := time.Now()
	minute = minute.UTC().Truncate(time.Minute)

	names := []string{TripUpdates, VehiclePositions, Alerts}
	results := make([]feed.Result, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		u, ok := c.cfg.Feeds[name]
		if !ok || u == "" {
			results[i] = feed.Result{Feed: name}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = c.fetcher.Fetch(ctx, name, u)
		}()
	}
	wg.Wait()

	m := agg.NewMinute()
	var fetches []feed.Result
	sawAlerts := false
	for _, r := range results {
		if r.Outcome == "" {
			continue // feed not configured
		}
		fetches = append(fetches, r)
		c.metrics.Fetches.WithLabelValues(r.Feed, r.Outcome).Inc()
		c.metrics.FetchSeconds.WithLabelValues(r.Feed).Observe(r.Duration.Seconds())
		if r.Err != nil {
			c.log.Warn("fetch failed", "feed", r.Feed, "status", r.Status, "err", r.Err)
			continue
		}
		c.metrics.FeedBytes.WithLabelValues(r.Feed).Set(float64(r.Bytes))
		if r.Outcome != feed.New {
			continue
		}
		res, err := gtfsrt.Decode(r.Body, m.Handler(), gtfsrt.Options{Language: c.cfg.Language})
		c.metrics.Skipped.Add(float64(res.Skipped))
		if err != nil {
			c.log.Warn("feed truncated", "feed", r.Feed, "entities", res.Entities, "err", err)
		}
		if r.Feed == Alerts {
			sawAlerts = true
		}
	}
	if sawAlerts {
		a := m.Alerts()
		c.alerts.Store(&a)
	}
	c.metrics.Observations.WithLabelValues("feed").Add(float64(m.TripUpdates))
	c.resolvePending(m)

	lines := m.Lines()
	if err := c.store.SaveMinute(ctx, minute, fetches, lines); err != nil {
		c.metrics.StoreFailures.Inc()
		return fmt.Errorf("save minute: %w", err)
	}
	c.last.Store(minute.Unix())
	c.metrics.LastMinute.Set(float64(minute.Unix()))

	if err := c.addToHour(ctx, minute, m); err != nil {
		c.metrics.StoreFailures.Inc()
		return fmt.Errorf("save hour: %w", err)
	}
	c.metrics.TickSeconds.Observe(time.Since(started).Seconds())
	c.log.Info("minute stored", "minute", minute.Format(time.RFC3339), "routes", len(lines),
		"delays", m.TripUpdates, "vehicles", m.Vehicles, "took_ms", time.Since(started).Milliseconds())
	return nil
}

func (c *Collector) resolvePending(m *agg.Minute) {
	pending := m.Pending()
	if len(pending) == 0 {
		return
	}
	ix := c.static.Load()
	if ix == nil {
		c.metrics.Pending.WithLabelValues("no_index").Add(float64(len(pending)))
		return
	}
	ok := 0
	for _, p := range pending {
		d, found := ix.Delay(p.TripID, p.StartDate, p.StopSeq, p.HasStopSeq, p.Estimate, c.cfg.Location)
		if !found {
			continue
		}
		m.AddResolved(p.Route, d)
		ok++
	}
	c.metrics.Pending.WithLabelValues("resolved").Add(float64(ok))
	c.metrics.Pending.WithLabelValues("failed").Add(float64(len(pending) - ok))
	c.metrics.Observations.WithLabelValues("static").Add(float64(ok))
}

// addToHour adds a minute to the hour accumulator and stores the hour when the
// minute belongs to a new one. The running hour is also stored, so that the API
// shows it before it ends.
func (c *Collector) addToHour(ctx context.Context, minute time.Time, m *agg.Minute) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	start := minute.Truncate(time.Hour)
	if c.hour != nil && !c.hour.Start().Equal(start) {
		if err := c.store.SaveHour(ctx, c.hour.Result()); err != nil {
			return err
		}
		c.hour = nil
	}
	if c.hour == nil {
		c.hour = agg.NewHour(start)
	}
	c.hour.Add(m)
	// Storing the running hour every 5 minutes keeps it visible without
	// rewriting every route's row each minute.
	if minute.Minute()%5 == 4 {
		return c.store.SaveHour(ctx, c.hour.Result())
	}
	return nil
}

// Flush stores the running hour, for shutdown.
func (c *Collector) Flush(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hour == nil {
		return nil
	}
	return c.store.SaveHour(ctx, c.hour.Result())
}

// Run calls Tick at the start of every minute until ctx ends. Ticks do not
// overlap: a minute that is still running when the next starts is skipped.
func (c *Collector) Run(ctx context.Context) {
	var busy atomic.Bool
	var running sync.WaitGroup
	defer running.Wait() // let a running minute finish before shutdown
	timer := time.NewTimer(time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-timer.C:
			timer.Reset(time.Until(now.Truncate(time.Minute).Add(time.Minute)))
			if !busy.CompareAndSwap(false, true) {
				c.log.Warn("previous minute still running; skipping", "minute", now.Truncate(time.Minute))
				continue
			}
			running.Add(1)
			go func() {
				defer running.Done()
				defer busy.Store(false)
				// The minute is not cancelled with ctx: a half-written minute
				// is worse than a shutdown that waits a few seconds.
				tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 55*time.Second)
				defer cancel()
				if err := c.Tick(tctx, now); err != nil && !errors.Is(err, context.Canceled) {
					c.log.Error("minute failed", "err", err)
				}
			}()
		}
	}
}

// ServiceDates returns yesterday, today and tomorrow in loc, as YYYYMMDD. Trips
// after midnight belong to the previous service day.
func ServiceDates(now time.Time, loc *time.Location) []string {
	t := now.In(loc)
	return []string{
		t.AddDate(0, 0, -1).Format("20060102"),
		t.Format("20060102"),
		t.AddDate(0, 0, 1).Format("20060102"),
	}
}

// LoadStatic builds the timetable index for the service dates around now. The
// source is a GTFS zip URL, a local zip file or a directory of GTFS text files.
func (c *Collector) LoadStatic(ctx context.Context, client *http.Client, now time.Time) error {
	src := c.cfg.StaticURL
	if src == "" {
		return nil
	}
	ix, size, err := c.readStatic(ctx, client, src, ServiceDates(now, c.cfg.Location))
	if err != nil {
		c.metrics.StaticLoads.WithLabelValues("error").Inc()
		return err
	}
	c.SetStatic(ix)
	c.metrics.StaticLoads.WithLabelValues("ok").Inc()
	c.log.Info("static timetable loaded", "trips", ix.Trips(), "dates", ix.Dates, "bytes", size)
	return nil
}

func (c *Collector) readStatic(ctx context.Context, client *http.Client, src string, dates []string) (*static.Index, int, error) {
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		fi, err := os.Stat(src)
		if err != nil {
			return nil, 0, fmt.Errorf("static: %w", err)
		}
		if fi.IsDir() {
			ix, err := static.LoadDir(src, dates)
			return ix, 0, err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return nil, 0, fmt.Errorf("static: %w", err)
		}
		ix, err := static.LoadZip(data, dates)
		return ix, len(data), err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("static download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("static download: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("static download: %w", err)
	}
	ix, err := static.LoadZip(data, dates)
	return ix, len(data), err
}

// RunStatic reloads the static timetable every day at the given local hour, and
// retries hourly after a failure.
func (c *Collector) RunStatic(ctx context.Context, client *http.Client, hour int) {
	for {
		now := time.Now().In(c.cfg.Location)
		next := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, c.cfg.Location)
		if !next.After(now) {
			next = next.AddDate(0, 0, 1)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		for ctx.Err() == nil {
			err := c.LoadStatic(ctx, client, time.Now())
			if err == nil {
				break
			}
			c.log.Error("static reload failed", "err", err)
			select {
			case <-ctx.Done():
			case <-time.After(time.Hour):
			}
		}
	}
}
