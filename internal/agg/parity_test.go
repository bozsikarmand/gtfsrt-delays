package agg_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/bozsikarmand/gtfsrt-delays/internal/agg"
	"github.com/bozsikarmand/gtfsrt-delays/internal/gtfsrt"
	"github.com/bozsikarmand/gtfsrt-delays/internal/static"
)

// golden is the output of tools/parity/golden.mts (the TypeScript collector).
type golden struct {
	Entities    map[string]int            `json:"entities"`
	TripUpdates int                       `json:"trip_updates"`
	Vehicles    int                       `json:"vehicles"`
	Lines       map[string]agg.Stats      `json:"lines"`
	TopStops    map[string][]agg.StopStat `json:"top_stops"`
	Pending     []struct {
		Trip  string  `json:"trip"`
		Route string  `json:"route"`
		Date  string  `json:"date"`
		Seq   *uint32 `json:"seq"`
		Est   int64   `json:"est"`
		// Resolved is the TypeScript resolver's delay (absent without an artifact).
		Resolved *int64 `json:"resolved"`
	} `json:"pending"`
	Alerts []struct {
		Routes []string `json:"routes"`
		Header string   `json:"header"`
	} `json:"alerts"`
}

// TestParityFixtures checks the Go port against the TypeScript collector on the
// committed fixtures.
func TestParityFixtures(t *testing.T) {
	want := checkParity(t, "../../testdata/rt", "../../testdata/parity/fixtures.json")

	// The static lookup from the GTFS text files must give the same delays as
	// the TypeScript resolver with its binary artifact built from the same files.
	ix, err := static.LoadDir("../../testdata/gtfs-mini", []string{"20261201"})
	if err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		t.Fatal(err)
	}
	resolved := 0
	for _, p := range want.Pending {
		var seq uint32
		if p.Seq != nil {
			seq = *p.Seq
		}
		d, ok := ix.Delay(p.Trip, p.Date, seq, p.Seq != nil, p.Est, loc)
		switch {
		case p.Resolved == nil && ok:
			t.Errorf("trip %s: resolved to %d, TypeScript did not resolve it", p.Trip, d)
		case p.Resolved != nil && !ok:
			t.Errorf("trip %s: not resolved, TypeScript gives %d", p.Trip, *p.Resolved)
		case p.Resolved != nil && d != *p.Resolved:
			t.Errorf("trip %s: delay %d, TypeScript gives %d", p.Trip, d, *p.Resolved)
		case ok:
			resolved++
		}
	}
	if resolved == 0 {
		t.Error("no pending trip was resolved; the fixture does not test the lookup")
	}
}

// TestParityFull runs the same check on full-size feeds when
// GTFSRT_PARITY_DIR holds trip_updates.pb, vehicle_positions.pb, alerts.pb and
// golden.json.
func TestParityFull(t *testing.T) {
	dir := os.Getenv("GTFSRT_PARITY_DIR")
	if dir == "" {
		t.Skip("GTFSRT_PARITY_DIR not set")
	}
	checkParity(t, dir, filepath.Join(dir, "golden.json"))
}

func checkParity(t *testing.T, feedDir, goldenPath string) golden {
	t.Helper()
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var want golden
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}

	m := agg.NewMinute()
	entities := map[string]int{}
	for _, name := range []string{"trip_updates", "vehicle_positions", "alerts"} {
		b, err := os.ReadFile(filepath.Join(feedDir, name+".pb"))
		if err != nil {
			t.Fatal(err)
		}
		res, err := gtfsrt.Decode(b, m.Handler(), gtfsrt.Options{Language: "hu"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Skipped != 0 {
			t.Errorf("%s: %d entities skipped", name, res.Skipped)
		}
		entities[name] = res.Entities
	}

	if !reflect.DeepEqual(entities, want.Entities) {
		t.Errorf("entities = %v, want %v", entities, want.Entities)
	}
	if m.TripUpdates != want.TripUpdates || m.Vehicles != want.Vehicles {
		t.Errorf("counts = %d/%d, want %d/%d", m.TripUpdates, m.Vehicles, want.TripUpdates, want.Vehicles)
	}

	got := m.Lines()
	if len(got) != len(want.Lines) {
		t.Errorf("%d routes, want %d", len(got), len(want.Lines))
	}
	for route, w := range want.Lines {
		if g := got[route]; g != w {
			t.Errorf("route %s: got %+v, want %+v", route, g, w)
		}
	}

	gotStops := m.TopStops()
	if len(gotStops) != len(want.TopStops) {
		t.Errorf("%d routes with stops, want %d", len(gotStops), len(want.TopStops))
	}
	for route, w := range want.TopStops {
		compareStops(t, route, gotStops[route], w)
	}

	pending := m.Pending()
	if len(pending) != len(want.Pending) {
		t.Fatalf("%d pending trips, want %d", len(pending), len(want.Pending))
	}
	for i, w := range want.Pending {
		g := pending[i]
		seqOK := (w.Seq == nil && !g.HasStopSeq) || (w.Seq != nil && g.HasStopSeq && *w.Seq == g.StopSeq)
		if g.TripID != w.Trip || g.Route != w.Route || g.StartDate != w.Date || g.Estimate != w.Est || !seqOK {
			t.Errorf("pending %d: got %+v, want %+v", i, g, w)
		}
	}

	alerts := m.Alerts()
	if len(alerts) != len(want.Alerts) {
		t.Fatalf("%d alerts, want %d", len(alerts), len(want.Alerts))
	}
	for i, w := range want.Alerts {
		if alerts[i].Header != w.Header || !slices.Equal(alerts[i].Routes, w.Routes) {
			t.Errorf("alert %d: got %q %v, want %q %v", i, alerts[i].Header, alerts[i].Routes, w.Header, w.Routes)
		}
	}
	return want
}

// compareStops allows a different order among stops with the same sum, and a
// different choice among them at the cut-off.
func compareStops(t *testing.T, route string, got, want []agg.StopStat) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("route %s: %d stops, want %d", route, len(got), len(want))
		return
	}
	for i := range want {
		if got[i].Sum != want[i].Sum {
			t.Errorf("route %s stop %d: sum %d, want %d", route, i, got[i].Sum, want[i].Sum)
			return
		}
	}
	cut := want[len(want)-1].Sum
	key := func(s agg.StopStat) agg.StopStat { return s }
	var g, w []agg.StopStat
	for i := range want {
		if want[i].Sum > cut {
			w = append(w, key(want[i]))
			g = append(g, key(got[i]))
		}
	}
	sortByStop := func(a, b agg.StopStat) int {
		if a.Stop < b.Stop {
			return -1
		}
		if a.Stop > b.Stop {
			return 1
		}
		return 0
	}
	slices.SortFunc(g, sortByStop)
	slices.SortFunc(w, sortByStop)
	if !slices.Equal(g, w) {
		t.Errorf("route %s: stops above the cut-off differ:\n got %v\nwant %v", route, g, w)
	}
}
