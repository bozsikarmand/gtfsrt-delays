// Package static loads the scheduled departure times of a GTFS feed and works out
// the delay of trips whose realtime update has no scheduled time.
package static

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Delays outside this range are treated as errors and dropped, whether they come
// from the timetable or from the feed.
const (
	MinDelay = -300
	MaxDelay = 3 * 3600
)

type stopTime struct {
	seq  uint32
	secs int32 // since the start of the service day
}

// Index maps trip ids to their scheduled stop times.
type Index struct {
	trips map[string][]stopTime
	// Dates are the service dates (YYYYMMDD) the index was built for.
	Dates []string
}

// Trips returns the number of indexed trips.
func (ix *Index) Trips() int { return len(ix.trips) }

// Scheduled returns the scheduled departure of a trip, in seconds from the start
// of its service day, at stop sequence seq. Without a sequence it returns the
// first stop; for an unknown sequence the closest stop before it.
func (ix *Index) Scheduled(tripID string, seq uint32, hasSeq bool) (int32, bool) {
	sts := ix.trips[tripID]
	if len(sts) == 0 {
		return 0, false
	}
	if !hasSeq {
		return sts[0].secs, true
	}
	i, found := slices.BinarySearchFunc(sts, seq, func(s stopTime, t uint32) int {
		switch {
		case s.seq < t:
			return -1
		case s.seq > t:
			return 1
		}
		return 0
	})
	if found {
		return sts[i].secs, true
	}
	if i == 0 {
		return 0, false
	}
	return sts[i-1].secs, true
}

// ServiceDayStart returns the reference time of a GTFS service day: noon local
// time minus 12 hours. It differs from midnight on daylight saving changes.
func ServiceDayStart(yyyymmdd string, loc *time.Location) (time.Time, error) {
	d, err := time.ParseInLocation("20060102", yyyymmdd, loc)
	if err != nil {
		return time.Time{}, err
	}
	noon := time.Date(d.Year(), d.Month(), d.Day(), 12, 0, 0, 0, loc)
	return noon.Add(-12 * time.Hour), nil
}

// Delay works out the delay of a trip from its estimated time. ok is false when
// the trip is unknown or the delay is outside [MinDelay, MaxDelay].
func (ix *Index) Delay(tripID, startDate string, seq uint32, hasSeq bool, estimate int64, loc *time.Location) (int64, bool) {
	secs, ok := ix.Scheduled(tripID, seq, hasSeq)
	if !ok {
		return 0, false
	}
	start, err := ServiceDayStart(startDate, loc)
	if err != nil {
		return 0, false
	}
	d := estimate - (start.Unix() + int64(secs))
	if d < MinDelay || d > MaxDelay {
		return 0, false
	}
	return d, true
}

// LoadZip builds an index from a GTFS zip for the given service dates. Only trips
// that run on one of the dates are kept.
func LoadZip(data []byte, dates []string) (*Index, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("static: open zip: %w", err)
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	open := func(name string) (io.ReadCloser, error) {
		f := files[name]
		if f == nil {
			return nil, nil
		}
		return f.Open()
	}
	return load(open, dates)
}

// LoadDir builds an index from a directory of GTFS text files.
func LoadDir(dir string, dates []string) (*Index, error) {
	return load(func(name string) (io.ReadCloser, error) {
		f, err := os.Open(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return f, err
	}, dates)
}

// load builds an index; open returns a nil reader for a missing file.
func load(open func(string) (io.ReadCloser, error), dates []string) (*Index, error) {
	services, err := activeServices(open, dates)
	if err != nil {
		return nil, err
	}
	trips := map[string]struct{}{}
	if err := readCSV(open, "trips.txt", true, []string{"service_id", "trip_id"}, func(r []string) error {
		if _, ok := services[r[0]]; ok {
			trips[r[1]] = struct{}{}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	ix := &Index{trips: make(map[string][]stopTime, len(trips)), Dates: dates}
	cols := []string{"trip_id", "stop_sequence", "departure_time", "arrival_time"}
	if err := readCSV(open, "stop_times.txt", true, cols, func(r []string) error {
		if _, ok := trips[r[0]]; !ok {
			return nil
		}
		t := r[2]
		if t == "" {
			t = r[3]
		}
		if t == "" {
			return nil
		}
		secs, err := parseGTFSTime(t)
		if err != nil {
			return err
		}
		seq, err := strconv.ParseUint(r[1], 10, 32)
		if err != nil {
			return fmt.Errorf("stop_sequence %q: %w", r[1], err)
		}
		ix.trips[r[0]] = append(ix.trips[r[0]], stopTime{seq: uint32(seq), secs: secs})
		return nil
	}); err != nil {
		return nil, err
	}
	for id, sts := range ix.trips {
		slices.SortFunc(sts, func(a, b stopTime) int { return int(a.seq) - int(b.seq) })
		ix.trips[id] = slices.Clip(sts)
	}
	return ix, nil
}

// activeServices returns the service ids that run on any of dates, from
// calendar.txt and calendar_dates.txt (either may be missing).
func activeServices(open func(string) (io.ReadCloser, error), dates []string) (map[string]struct{}, error) {
	type day struct {
		date    string
		weekday int // 0 = monday
	}
	days := make([]day, 0, len(dates))
	for _, d := range dates {
		t, err := time.Parse("20060102", d)
		if err != nil {
			return nil, fmt.Errorf("static: date %q: %w", d, err)
		}
		days = append(days, day{d, (int(t.Weekday()) + 6) % 7})
	}
	active := map[string]map[string]bool{} // service -> date -> runs
	set := func(svc, date string, on bool) {
		if active[svc] == nil {
			active[svc] = map[string]bool{}
		}
		active[svc][date] = on
	}
	weekdays := []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}
	cols := append([]string{"service_id", "start_date", "end_date"}, weekdays...)
	if err := readCSV(open, "calendar.txt", false, cols, func(r []string) error {
		for _, d := range days {
			if d.date >= r[1] && d.date <= r[2] && r[3+d.weekday] == "1" {
				set(r[0], d.date, true)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := readCSV(open, "calendar_dates.txt", false, []string{"service_id", "date", "exception_type"}, func(r []string) error {
		if slices.Contains(dates, r[1]) {
			set(r[0], r[1], r[2] == "1")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	out := map[string]struct{}{}
	for svc, byDate := range active {
		for _, on := range byDate {
			if on {
				out[svc] = struct{}{}
				break
			}
		}
	}
	return out, nil
}

// readCSV streams a GTFS file and passes the named columns to fn, in order.
func readCSV(open func(string) (io.ReadCloser, error), name string, required bool, cols []string, fn func([]string) error) error {
	rc, err := open(name)
	if err != nil {
		return fmt.Errorf("static: %s: %w", name, err)
	}
	if rc == nil {
		if required {
			return fmt.Errorf("static: %s missing", name)
		}
		return nil
	}
	defer rc.Close()
	r := csv.NewReader(rc)
	r.ReuseRecord = true
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return fmt.Errorf("static: %s header: %w", name, err)
	}
	idx := make([]int, len(cols))
	for i, c := range cols {
		idx[i] = -1
		for j, h := range header {
			if strings.TrimSpace(strings.TrimPrefix(h, "\ufeff")) == c {
				idx[i] = j
			}
		}
		if idx[i] < 0 && c != "arrival_time" && c != "departure_time" {
			return fmt.Errorf("static: %s has no %s column", name, c)
		}
	}
	vals := make([]string, len(cols))
	for line := 2; ; line++ {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("static: %s: %w", name, err)
		}
		for i, j := range idx {
			vals[i] = ""
			if j >= 0 && j < len(rec) {
				vals[i] = strings.TrimSpace(rec[j])
			}
		}
		if err := fn(vals); err != nil {
			return fmt.Errorf("static: %s line %d: %w", name, line, err)
		}
	}
}

// parseGTFSTime parses H:MM:SS, where hours may exceed 23.
func parseGTFSTime(s string) (int32, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("time %q", s)
	}
	var v [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("time %q", s)
		}
		v[i] = n
	}
	if v[1] > 59 || v[2] > 59 {
		return 0, fmt.Errorf("time %q", s)
	}
	return int32(v[0]*3600 + v[1]*60 + v[2]), nil
}
