package agg

import "time"

// HourStopTopN is the number of stops kept per route and hour.
const HourStopTopN = 30

// HourLine is one route's statistics for an hour.
type HourLine struct {
	Stats
	// VehicleMinutes sums the vehicles seen in each minute.
	VehicleMinutes int        `json:"vehicle_minutes"`
	Stops          []StopStat `json:"stops,omitempty"`
}

// HourResult is a finished hour.
type HourResult struct {
	Start   time.Time
	Minutes int // minutes that contributed
	Lines   map[string]HourLine
	Network Stats
}

type hourLine struct {
	delays   []int64
	vehMin   int
	resolved int
	stops    map[string]*StopStat
}

// Hour keeps every observation of the current hour in memory, so the hourly
// percentiles are exact rather than combined from per-minute values.
type Hour struct {
	start   time.Time
	minutes int
	lines   map[string]*hourLine
}

// NewHour starts an hour.
func NewHour(start time.Time) *Hour {
	return &Hour{start: start.Truncate(time.Hour), lines: map[string]*hourLine{}}
}

// Start returns the start of the hour.
func (h *Hour) Start() time.Time { return h.start }

// Add merges a minute into the hour.
func (h *Hour) Add(m *Minute) {
	h.minutes++
	for route, l := range m.lines {
		hl := h.lines[route]
		if hl == nil {
			hl = &hourLine{stops: map[string]*StopStat{}}
			h.lines[route] = hl
		}
		hl.delays = append(hl.delays, l.delays...)
		hl.vehMin += l.vehicles
		hl.resolved += l.resolved
	}
	for route, stops := range m.TopStops() {
		hl := h.lines[route]
		for _, s := range stops {
			cur := hl.stops[s.Stop]
			if cur == nil {
				cur = &StopStat{Stop: s.Stop}
				hl.stops[s.Stop] = cur
			}
			cur.Sum += s.Sum
			cur.N += s.N
		}
	}
}

// Result computes the hour's statistics.
func (h *Hour) Result() HourResult {
	res := HourResult{Start: h.start, Minutes: h.minutes, Lines: make(map[string]HourLine, len(h.lines))}
	var all []int64
	for route, hl := range h.lines {
		all = append(all, hl.delays...)
		st := Compute(append([]int64(nil), hl.delays...))
		st.Res = hl.resolved
		line := HourLine{Stats: st, VehicleMinutes: hl.vehMin}
		if len(hl.stops) > 0 {
			arr := make([]StopStat, 0, len(hl.stops))
			for _, s := range hl.stops {
				arr = append(arr, *s)
			}
			sortStops(arr)
			if len(arr) > HourStopTopN {
				arr = arr[:HourStopTopN]
			}
			line.Stops = arr
		}
		res.Lines[route] = line
	}
	res.Network = Compute(all)
	return res
}
