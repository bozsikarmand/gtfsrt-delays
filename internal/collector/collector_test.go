package collector

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/bozsikarmand/gtfsrt-delays/internal/api"
	"github.com/bozsikarmand/gtfsrt-delays/internal/feed"
	"github.com/bozsikarmand/gtfsrt-delays/internal/static"
	"github.com/bozsikarmand/gtfsrt-delays/internal/store"
)

// feedServer serves the fixtures; the trip updates feed fails while broken is set.
func feedServer(t *testing.T, broken *bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/trip_updates.pb" && *broken {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		b, err := os.ReadFile("../../testdata/rt" + r.URL.Path)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func setup(t *testing.T, broken *bool) (*Collector, *store.Store, *Metrics) {
	t.Helper()
	srv := feedServer(t, broken)
	st, err := store.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	loc, _ := time.LoadLocation("Europe/Budapest")
	m := NewMetrics(prometheus.NewRegistry())
	f := feed.NewFetcher("")
	f.Backoff = time.Millisecond
	c := New(Config{
		Feeds: map[string]string{
			TripUpdates:      srv.URL + "/trip_updates.pb",
			VehiclePositions: srv.URL + "/vehicle_positions.pb",
			Alerts:           srv.URL + "/alerts.pb",
		},
		Location: loc,
		Language: "hu",
	}, f, st, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ix, err := static.LoadDir("../../testdata/gtfs-mini", []string{"20261201"})
	if err != nil {
		t.Fatal(err)
	}
	c.SetStatic(ix)
	return c, st, m
}

func TestTickStoresMinuteAndHour(t *testing.T) {
	broken := false
	c, st, m := setup(t, &broken)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 8, 58, 30, 0, time.UTC)

	if err := c.Tick(ctx, t0); err != nil {
		t.Fatal(err)
	}
	minute, rows, err := st.LatestMinute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !minute.Equal(t0.Truncate(time.Minute)) || len(rows) != 4 {
		t.Fatalf("minute %v, %d routes", minute, len(rows))
	}
	res := 0
	for _, r := range rows {
		res += r.Res
	}
	if res == 0 {
		t.Error("no delay was resolved from the static timetable")
	}
	if got := testutil.ToFloat64(m.Fetches.WithLabelValues(TripUpdates, feed.New)); got != 1 {
		t.Errorf("fetches = %v", got)
	}
	if len(c.Alerts()) == 0 {
		t.Error("alerts not kept")
	}

	// Same feeds a minute later: duplicates, nothing new to aggregate.
	if err := c.Tick(ctx, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := testutil.ToFloat64(m.Fetches.WithLabelValues(TripUpdates, feed.Duplicate)); got != 1 {
		t.Errorf("duplicates = %v", got)
	}

	// The next hour stores the previous one.
	broken = true
	if err := c.Tick(ctx, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	hours, err := st.NetworkHours(ctx, t0.Truncate(time.Hour), t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(hours) != 1 || hours[0].Minutes != 2 || hours[0].N == 0 {
		t.Fatalf("hours %+v", hours)
	}
	if got := testutil.ToFloat64(m.Fetches.WithLabelValues(TripUpdates, feed.Error)); got != 1 {
		t.Errorf("errors = %v", got)
	}
	counts, err := st.FetchCounts(ctx, t0.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if counts[feed.New] != 3 || counts[feed.Duplicate] != 5 || counts[feed.Error] != 1 {
		t.Errorf("fetch log %v", counts)
	}
}

func TestAPI(t *testing.T) {
	broken := false
	c, st, _ := setup(t, &broken)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 8, 4, 0, 0, time.UTC) // minute 4: the running hour is stored
	if err := c.Tick(ctx, t0); err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation("Europe/Budapest")
	a := &api.Server{Store: st, Source: c, Location: loc, Stale: 5 * time.Minute, Now: func() time.Time { return t0.Add(time.Minute) }}
	srv := httptest.NewServer(a.Handler(nil))
	defer srv.Close()

	get := func(path string, wantStatus int, v any) {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s: status %d, want %d", path, resp.StatusCode, wantStatus)
		}
		if v != nil {
			if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
		}
	}

	var health map[string]any
	get("/healthz", 200, &health)
	if health["status"] != "ok" {
		t.Errorf("health %v", health)
	}
	var now struct {
		Routes []store.RouteStats `json:"routes"`
	}
	get("/api/v1/now", 200, &now)
	if len(now.Routes) != 4 {
		t.Errorf("now: %d routes", len(now.Routes))
	}
	var hours struct {
		Hours []store.RouteStats `json:"hours"`
	}
	get("/api/v1/routes/3470/hours?date=2026-12-01", 200, &hours)
	if len(hours.Hours) != 1 || hours.Hours[0].N == 0 {
		t.Errorf("route hours %+v", hours)
	}
	get("/api/v1/network/hours?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z", 200, nil)
	var alerts struct {
		Alerts []struct{ Header string } `json:"alerts"`
	}
	get("/api/v1/alerts", 200, &alerts)
	if len(alerts.Alerts) == 0 {
		t.Error("no alerts")
	}
	get("/api/v1/network/hours?date=2026-13-01", 400, nil)
	get("/api/v1/network/hours?from=2026-12-02T00:00:00Z&to=2026-12-01T00:00:00Z", 400, nil)
	get("/api/v1/network/hours?from=2026-01-01T00:00:00Z&to=2026-12-01T00:00:00Z", 400, nil)

	a.Now = func() time.Time { return t0.Add(time.Hour) }
	get("/healthz", 503, &health)
	if health["status"] != "stale" {
		t.Errorf("health %v", health)
	}
}

func TestPrune(t *testing.T) {
	broken := false
	c, st, _ := setup(t, &broken)
	ctx := context.Background()
	old := time.Now().Add(-3 * 24 * time.Hour)
	if err := c.Tick(ctx, old); err != nil {
		t.Fatal(err)
	}
	n, err := st.Prune(ctx, time.Now())
	if err != nil || n != 4 {
		t.Errorf("pruned %d rows, err %v (want the 4 minute rows; fetch logs are kept 30 days)", n, err)
	}
}

func TestServiceDates(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Budapest")
	got := ServiceDates(time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC), loc) // 00:30 on 1 January
	if want := []string{"20261231", "20270101", "20270102"}; got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("got %v", got)
	}
}

func TestLoadStaticSources(t *testing.T) {
	broken := false
	c, _, m := setup(t, &broken)
	now := time.Now()
	c.cfg.StaticURL = "../../testdata/gtfs-mini"
	if err := c.LoadStatic(context.Background(), http.DefaultClient, now); err != nil {
		t.Fatalf("directory: %v", err)
	}
	if c.static.Load().Trips() == 0 {
		t.Error("no trips from the directory")
	}
	c.cfg.StaticURL = "../../testdata/missing.zip"
	if err := c.LoadStatic(context.Background(), http.DefaultClient, now); err == nil {
		t.Error("missing file must fail")
	}
	if got := testutil.ToFloat64(m.StaticLoads.WithLabelValues("error")); got != 1 {
		t.Errorf("error loads = %v", got)
	}
}
