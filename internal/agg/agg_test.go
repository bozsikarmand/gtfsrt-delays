package agg

import (
	"testing"
	"time"

	"github.com/bozsikarmand/gtfsrt-delays/internal/gtfsrt"
)

func TestCompute(t *testing.T) {
	for _, c := range []struct {
		name   string
		delays []int64
		want   Stats
	}{
		{"empty", nil, Stats{}},
		{"one", []int64{42}, Stats{N: 1, Avg: 42, Med: 42, P90: 42, Max: 42}},
		// avg -2.5 rounds to -2 (half up, as Math.round in JavaScript)
		{"negative half", []int64{-5, 0}, Stats{N: 2, Avg: -2, Med: 0, P90: 0, Max: 0}},
		// med is the upper median (index n/2); p90 index floor(0.9n)
		{"ten", []int64{900, 10, 20, 30, 40, 50, 60, 70, 80, 300},
			Stats{N: 10, Avg: 156, Med: 60, P90: 900, Max: 900, Late: 2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Compute(c.delays); got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func tu(trip, route string, delay int64, stops ...gtfsrt.StopDelay) *gtfsrt.TripUpdate {
	return &gtfsrt.TripUpdate{TripID: trip, RouteID: route, Delay: delay, HasDelay: true, StopDelays: stops}
}

func TestMinute(t *testing.T) {
	m := NewMinute()
	m.AddTripUpdate(tu("A_1", "", 120, gtfsrt.StopDelay{StopID: "S1", Delay: 100}, gtfsrt.StopDelay{StopID: "S2", Delay: 140}))
	m.AddTripUpdate(tu("A_2", "", 30, gtfsrt.StopDelay{StopID: "S9", Delay: 30}))
	m.AddTripUpdate(&gtfsrt.TripUpdate{TripID: "B_1", StartDate: "20261201", Pending: &gtfsrt.Pending{Estimate: 5}})
	m.AddTripUpdate(&gtfsrt.TripUpdate{TripID: "B_2", Pending: &gtfsrt.Pending{Estimate: 5}}) // no start date: dropped
	m.AddVehicle(&gtfsrt.VehiclePosition{TripID: "C_1"})
	m.AddResolved("A", 400)

	lines := m.Lines()
	if got := lines["A"]; got != (Stats{N: 3, Avg: 183, Med: 120, P90: 400, Max: 400, Late: 1, Res: 1}) {
		t.Errorf("A = %+v", got)
	}
	if got := lines["C"]; got != (Stats{Veh: 1}) {
		t.Errorf("C = %+v", got)
	}
	if _, ok := lines["B"]; ok {
		t.Error("B has only a pending trip and must not be a line")
	}
	if len(m.Pending()) != 1 || m.Pending()[0].Route != "B" {
		t.Errorf("pending %+v", m.Pending())
	}
	stops := m.TopStops()
	if len(stops["A"]) != 2 || stops["A"][0].Stop != "S2" {
		t.Errorf("stops %+v (the 30 s trip must not add S9)", stops)
	}
	if m.TripUpdates != 2 || m.Vehicles != 1 {
		t.Errorf("counts %d %d", m.TripUpdates, m.Vehicles)
	}
}

// The hour's median comes from all observations, not from the minute medians.
func TestHourIsExact(t *testing.T) {
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	h := NewHour(start.Add(17 * time.Minute))
	if !h.Start().Equal(start) {
		t.Fatalf("start %v", h.Start())
	}
	m1 := NewMinute()
	for _, d := range []int64{0, 0, 600} {
		m1.AddTripUpdate(tu("A_1", "", d))
	}
	m2 := NewMinute()
	for _, d := range []int64{500, 500} {
		m2.AddTripUpdate(tu("A_1", "", d))
	}
	m2.AddVehicle(&gtfsrt.VehiclePosition{TripID: "A_1"})
	h.Add(m1)
	h.Add(m2)
	r := h.Result()
	a := r.Lines["A"]
	// minute medians are 0 and 500; the median of all five values is 500
	if a.N != 5 || a.Med != 500 || a.Max != 600 || a.Late != 3 || a.VehicleMinutes != 1 {
		t.Errorf("A = %+v", a)
	}
	if r.Minutes != 2 || r.Network.N != 5 {
		t.Errorf("result %+v", r)
	}
}

func TestHourStops(t *testing.T) {
	h := NewHour(time.Time{})
	for range 2 {
		m := NewMinute()
		m.AddTripUpdate(tu("A_1", "", 120, gtfsrt.StopDelay{StopID: "S1", Delay: 100}))
		h.Add(m)
	}
	if got := h.Result().Lines["A"].Stops; len(got) != 1 || got[0] != (StopStat{Stop: "S1", Sum: 200, N: 2}) {
		t.Errorf("stops %+v", got)
	}
}

func TestFeedDelaysOutsideTheWindowAreDropped(t *testing.T) {
	m := NewMinute()
	stop := gtfsrt.StopDelay{StopID: "S1", Delay: 15634}
	m.AddTripUpdate(tu("A_1", "", -300))
	m.AddTripUpdate(tu("A_2", "", 10800))
	m.AddTripUpdate(tu("A_3", "", -301))
	m.AddTripUpdate(tu("A_4", "", 10801, stop))
	m.AddTripUpdate(tu("B_1", "", 15634, stop))

	if got := m.Lines()["A"]; got != (Stats{N: 2, Avg: 5250, Med: 10800, P90: 10800, Max: 10800, Late: 1}) {
		t.Errorf("A = %+v", got)
	}
	if _, ok := m.Lines()["B"]; ok {
		t.Error("B has only a dropped delay and must not be a line")
	}
	if len(m.TopStops()) != 0 {
		t.Errorf("stops of dropped trips kept: %+v", m.TopStops())
	}
	if m.TripUpdates != 2 || len(m.Pending()) != 0 {
		t.Errorf("trip updates %d, pending %d", m.TripUpdates, len(m.Pending()))
	}
}
