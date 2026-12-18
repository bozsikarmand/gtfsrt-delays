// Package agg turns decoded feed entities into per-route delay statistics for one
// minute and for one hour.
package agg

import (
	"cmp"
	"math"
	"slices"

	"github.com/bozsikarmand/gtfsrt-delays/internal/gtfsrt"
	"github.com/bozsikarmand/gtfsrt-delays/internal/static"
)

const (
	// LateSeconds is the delay from which a vehicle counts as late.
	LateSeconds = 300
	// StopDelayMin is the vehicle delay from which its stops enter the stop list.
	StopDelayMin = 60
	// StopTopN is the number of stops kept per route and minute.
	StopTopN = 15
)

// Stats are delay statistics in seconds. Med and P90 are taken from the sorted
// values at index n/2 and n*0.9 (no interpolation); Avg is rounded half up.
type Stats struct {
	N    int   `json:"n"`
	Avg  int64 `json:"avg"`
	Med  int64 `json:"med"`
	P90  int64 `json:"p90"`
	Max  int64 `json:"max"`
	Late int   `json:"late"`
	Veh  int   `json:"veh"`
	// Res counts the values worked out from the static timetable.
	Res int `json:"res,omitempty"`
}

// StopStat is the summed delay at one stop.
type StopStat struct {
	Stop string `json:"stop"`
	Sum  int64  `json:"sum"`
	N    int    `json:"n"`
}

// PendingTrip is a trip whose delay needs the static timetable.
type PendingTrip struct {
	TripID    string
	Route     string
	StartDate string
	gtfsrt.Pending
}

// Compute returns the statistics of delays. It sorts delays in place.
func Compute(delays []int64) Stats {
	n := len(delays)
	if n == 0 {
		return Stats{}
	}
	slices.Sort(delays)
	var sum int64
	late := 0
	for _, d := range delays {
		sum += d
		if d >= LateSeconds {
			late++
		}
	}
	return Stats{
		N:    n,
		Avg:  roundHalfUp(float64(sum) / float64(n)),
		Med:  delays[n/2],
		P90:  delays[int(math.Floor(float64(n)*0.9))],
		Max:  delays[n-1],
		Late: late,
	}
}

// roundHalfUp rounds like JavaScript's Math.round (halves towards +Inf).
func roundHalfUp(x float64) int64 { return int64(math.Floor(x + 0.5)) }

type line struct {
	delays   []int64
	vehicles int
	resolved int
}

// Minute collects one minute of observations.
type Minute struct {
	lines   map[string]*line
	stops   map[string]map[string]*StopStat
	alerts  []gtfsrt.Alert
	pending []PendingTrip
	// TripUpdates counts trip updates with a delay; Vehicles counts positions.
	TripUpdates, Vehicles int
}

// NewMinute returns an empty minute.
func NewMinute() *Minute {
	return &Minute{lines: map[string]*line{}, stops: map[string]map[string]*StopStat{}}
}

func (m *Minute) line(route string) *line {
	l := m.lines[route]
	if l == nil {
		l = &line{}
		m.lines[route] = l
	}
	return l
}

// AddTripUpdate adds a trip update; trips without a delay go to the pending list.
// Delays outside [static.MinDelay, static.MaxDelay] are dropped, as they are for
// trips looked up in the timetable.
func (m *Minute) AddTripUpdate(tu *gtfsrt.TripUpdate) {
	route := gtfsrt.RouteOf(tu.TripID, tu.RouteID)
	if route == "" {
		return
	}
	if !tu.HasDelay {
		if tu.Pending != nil && tu.StartDate != "" {
			m.pending = append(m.pending, PendingTrip{TripID: tu.TripID, Route: route, StartDate: tu.StartDate, Pending: *tu.Pending})
		}
		return
	}
	if tu.Delay < static.MinDelay || tu.Delay > static.MaxDelay {
		return
	}
	l := m.line(route)
	l.delays = append(l.delays, tu.Delay)
	m.TripUpdates++
	if tu.Delay >= StopDelayMin && len(tu.StopDelays) > 0 {
		byStop := m.stops[route]
		if byStop == nil {
			byStop = map[string]*StopStat{}
			m.stops[route] = byStop
		}
		for _, sd := range tu.StopDelays {
			s := byStop[sd.StopID]
			if s == nil {
				s = &StopStat{Stop: sd.StopID}
				byStop[sd.StopID] = s
			}
			s.Sum += sd.Delay
			s.N++
		}
	}
}

// AddResolved adds a delay worked out from the static timetable.
func (m *Minute) AddResolved(route string, delay int64) {
	l := m.line(route)
	l.delays = append(l.delays, delay)
	l.resolved++
}

// AddVehicle counts a vehicle position.
func (m *Minute) AddVehicle(vp *gtfsrt.VehiclePosition) {
	route := gtfsrt.RouteOf(vp.TripID, vp.RouteID)
	if route == "" {
		return
	}
	m.line(route).vehicles++
	m.Vehicles++
}

// AddAlert keeps an alert.
func (m *Minute) AddAlert(a *gtfsrt.Alert) { m.alerts = append(m.alerts, *a) }

// Handler returns a decoder handler that feeds this minute.
func (m *Minute) Handler() gtfsrt.Handler {
	return gtfsrt.Handler{TripUpdate: m.AddTripUpdate, VehiclePosition: m.AddVehicle, Alert: m.AddAlert}
}

// Pending returns the trips that wait for the static timetable.
func (m *Minute) Pending() []PendingTrip { return m.pending }

// Alerts returns the alerts of the minute.
func (m *Minute) Alerts() []gtfsrt.Alert { return m.alerts }

// Lines returns the statistics per route. Routes with vehicles but no delay
// have zero statistics.
func (m *Minute) Lines() map[string]Stats {
	out := make(map[string]Stats, len(m.lines))
	for route, l := range m.lines {
		if len(l.delays) == 0 && l.vehicles == 0 {
			continue
		}
		st := Compute(slices.Clone(l.delays))
		st.Veh = l.vehicles
		st.Res = l.resolved
		out[route] = st
	}
	return out
}

// Delays returns the raw delays per route, for the hour accumulator.
func (m *Minute) Delays() map[string][]int64 {
	out := make(map[string][]int64, len(m.lines))
	for route, l := range m.lines {
		out[route] = l.delays
	}
	return out
}

// TopStops returns up to StopTopN stops per route, by summed delay.
func (m *Minute) TopStops() map[string][]StopStat {
	out := map[string][]StopStat{}
	for route, byStop := range m.stops {
		arr := make([]StopStat, 0, len(byStop))
		for _, s := range byStop {
			arr = append(arr, *s)
		}
		sortStops(arr)
		if len(arr) > StopTopN {
			arr = arr[:StopTopN]
		}
		out[route] = arr
	}
	return out
}

// sortStops orders by summed delay, then by stop id so that ties are stable.
func sortStops(arr []StopStat) {
	slices.SortFunc(arr, func(a, b StopStat) int {
		if c := cmp.Compare(b.Sum, a.Sum); c != 0 {
			return c
		}
		return cmp.Compare(a.Stop, b.Stop)
	})
}
