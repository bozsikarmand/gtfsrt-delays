package static

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
	"time"
)

func mustZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var feed = map[string]string{
	"calendar.txt": "\ufeffservice_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n" +
		"WK,1,1,1,1,1,0,0,20260101,20261231\n" +
		"WE,0,0,0,0,0,1,1,20260101,20261231\n",
	"calendar_dates.txt": "service_id,date,exception_type\nWK,20261225,2\nXMAS,20261225,1\n",
	"trips.txt":          "route_id,service_id,trip_id\nR1,WK,T1\nR1,WE,T2\nR2,XMAS,T3\n",
	"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n" +
		"T1,08:00:00,08:01:00,S1,1\n" +
		"T1,08:10:00,,S2,3\n" +
		"T1,24:30:00,24:31:00,S3,7\n" +
		"T2,09:00:00,09:00:00,S1,1\n" +
		"T3,10:00:00,10:00:00,S1,1\n",
}

func TestServicesAndLookup(t *testing.T) {
	ix, err := LoadZip(mustZip(t, feed), []string{"20261201"}) // a Tuesday
	if err != nil {
		t.Fatal(err)
	}
	if ix.Trips() != 1 {
		t.Fatalf("%d trips, want only T1", ix.Trips())
	}
	for _, c := range []struct {
		seq    uint32
		hasSeq bool
		want   int32
		ok     bool
	}{
		{0, false, 8*3600 + 60, true},    // no sequence: first stop, departure
		{3, true, 8*3600 + 600, true},    // arrival when departure is empty
		{5, true, 8*3600 + 600, true},    // unknown sequence: the stop before it
		{7, true, 24*3600 + 31*60, true}, // past midnight
		{9, true, 24*3600 + 31*60, true},
	} {
		got, ok := ix.Scheduled("T1", c.seq, c.hasSeq)
		if ok != c.ok || got != c.want {
			t.Errorf("seq %d: got %d %v, want %d %v", c.seq, got, ok, c.want, c.ok)
		}
	}
	if _, ok := ix.Scheduled("T2", 1, true); ok {
		t.Error("T2 runs on weekends only")
	}

	// Christmas: WK removed, XMAS added.
	ix, err = LoadZip(mustZip(t, feed), []string{"20261225"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ix.Scheduled("T3", 1, true); !ok || ix.Trips() != 1 {
		t.Errorf("Christmas: %d trips, T3 found %v", ix.Trips(), ok)
	}
}

func TestSequenceBeforeFirstStop(t *testing.T) {
	ix, err := LoadZip(mustZip(t, feed), []string{"20261201"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ix.Scheduled("T1", 0, true); ok {
		t.Error("sequence 0 is before the first stop (1)")
	}
}

func TestServiceDayStart(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ date, want string }{
		{"20261201", "2026-11-30T23:00:00Z"}, // midnight CET
		{"20260701", "2026-06-30T22:00:00Z"}, // midnight CEST
		// spring forward on 29 March: noon CEST minus 12 h is 23:00 CET the day
		// before, one hour before local midnight
		{"20260329", "2026-03-28T22:00:00Z"},
	} {
		got, err := ServiceDayStart(c.date, loc)
		if err != nil {
			t.Fatal(err)
		}
		if s := got.UTC().Format(time.RFC3339); s != c.want {
			t.Errorf("%s: %s, want %s", c.date, s, c.want)
		}
	}
}

func TestDelayWindow(t *testing.T) {
	ix, err := LoadZip(mustZip(t, feed), []string{"20261201"})
	if err != nil {
		t.Fatal(err)
	}
	start, _ := ServiceDayStart("20261201", time.UTC)
	sched := start.Unix() + 8*3600 + 60
	for _, c := range []struct {
		est  int64
		want int64
		ok   bool
	}{
		{sched + 90, 90, true},
		{sched - 300, -300, true},
		{sched - 301, 0, false},
		{sched + MaxDelay + 1, 0, false},
	} {
		d, ok := ix.Delay("T1", "20261201", 1, true, c.est, time.UTC)
		if ok != c.ok || d != c.want {
			t.Errorf("est %+d: got %d %v", c.est-sched, d, ok)
		}
	}
	if _, ok := ix.Delay("T1", "bad", 1, true, sched, time.UTC); ok {
		t.Error("bad start date must fail")
	}
}

func TestErrors(t *testing.T) {
	bad := map[string]string{"trips.txt": "route_id,trip_id\nR,T\n", "stop_times.txt": "trip_id\n"}
	if _, err := LoadZip(mustZip(t, bad), []string{"20261201"}); err == nil || !strings.Contains(err.Error(), "service_id") {
		t.Errorf("missing column: %v", err)
	}
	if _, err := LoadZip([]byte("not a zip"), nil); err == nil {
		t.Error("bad zip must fail")
	}
	noTrips := map[string]string{"stop_times.txt": "trip_id\n"}
	if _, err := LoadZip(mustZip(t, noTrips), []string{"20261201"}); err == nil {
		t.Error("missing trips.txt must fail")
	}
	for _, s := range []string{"8:00", "08:60:00", "x:00:00", "-1:00:00"} {
		if _, err := parseGTFSTime(s); err == nil {
			t.Errorf("%q must fail", s)
		}
	}
}

func TestLoadDirFixture(t *testing.T) {
	ix, err := LoadDir("../../testdata/gtfs-mini", []string{"20261201"})
	if err != nil {
		t.Fatal(err)
	}
	if ix.Trips() == 0 {
		t.Error("no trips in the fixture")
	}
}
