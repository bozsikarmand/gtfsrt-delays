package gtfsrt

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
	"google.golang.org/protobuf/proto"
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../testdata/rt/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAgainstOfficialBindings decodes the fixtures with the generated GTFS
// Realtime bindings and compares every field the hand-written decoder reads.
// The scheduled times of the realcity extension are not in the official schema,
// so delays are compared with the times read from the unknown fields.
// GTFSRT_PARITY_DIR adds full-size feeds to the comparison.
func TestAgainstOfficialBindings(t *testing.T) {
	dirs := []string{"../../testdata/rt"}
	if d := os.Getenv("GTFSRT_PARITY_DIR"); d != "" {
		dirs = append(dirs, d)
	}
	for _, dir := range dirs {
		for _, name := range []string{"trip_updates.pb", "vehicle_positions.pb", "alerts.pb"} {
			t.Run(filepath.Base(dir)+"/"+name, func(t *testing.T) {
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				compareWithBindings(t, b)
			})
		}
	}
}

func compareWithBindings(t *testing.T, b []byte) {
	{
		{
			var fm gtfs.FeedMessage
			if err := proto.Unmarshal(b, &fm); err != nil {
				t.Fatal(err)
			}
			var tus []*TripUpdate
			var vps []*VehiclePosition
			var als []*Alert
			res, err := Decode(b, Handler{
				TripUpdate:      func(x *TripUpdate) { tus = append(tus, x) },
				VehiclePosition: func(x *VehiclePosition) { vps = append(vps, x) },
				Alert:           func(x *Alert) { als = append(als, x) },
			}, Options{Language: "hu"})
			if err != nil {
				t.Fatal(err)
			}
			if res.Timestamp != fm.GetHeader().GetTimestamp() || res.Entities != len(fm.GetEntity()) {
				t.Fatalf("header/entities: got %d/%d, want %d/%d", res.Timestamp, res.Entities,
					fm.GetHeader().GetTimestamp(), len(fm.GetEntity()))
			}

			ti, vi, ai := 0, 0, 0
			for _, e := range fm.GetEntity() {
				if tu := e.GetTripUpdate(); tu != nil {
					if !hasAnyTime(tu) {
						continue
					}
					if ti >= len(tus) {
						t.Fatalf("missing trip update %s", tu.GetTrip().GetTripId())
					}
					got := tus[ti]
					ti++
					if got.TripID != tu.GetTrip().GetTripId() || got.RouteID != tu.GetTrip().GetRouteId() ||
						got.StartDate != tu.GetTrip().GetStartDate() || got.VehicleID != tu.GetVehicle().GetId() {
						t.Errorf("ids: got %+v", got)
					}
					if got.HasDelay {
						if want, ok := medianFromBindings(tu); !ok || want != got.Delay {
							t.Errorf("trip %s: delay %d, bindings give %d (%v)", got.TripID, got.Delay, want, ok)
						}
					}
				}
				if vp := e.GetVehicle(); vp != nil && vp.Position != nil {
					got := vps[vi]
					vi++
					if got.Lat != vp.GetPosition().GetLatitude() || got.Lon != vp.GetPosition().GetLongitude() ||
						got.TripID != vp.GetTrip().GetTripId() || got.VehicleID != vp.GetVehicle().GetId() ||
						got.Timestamp != vp.GetTimestamp() {
						t.Errorf("vehicle: got %+v", got)
					}
				}
				if a := e.GetAlert(); a != nil {
					got := als[ai]
					ai++
					var routes []string
					for _, ie := range a.GetInformedEntity() {
						if ie.RouteId != nil && !slices.Contains(routes, ie.GetRouteId()) {
							routes = append(routes, ie.GetRouteId())
						}
					}
					if len(routes) != len(got.Routes) {
						t.Errorf("alert routes: got %v, want %v", got.Routes, routes)
					}
					if want := pick(a.GetHeaderText(), "hu"); got.Header != want {
						t.Errorf("alert header: got %q, want %q", got.Header, want)
					}
				}
			}
			if ti != len(tus) || vi != len(vps) || ai != len(als) {
				t.Errorf("extra entities: %d/%d trips, %d/%d vehicles, %d/%d alerts", ti, len(tus), vi, len(vps), ai, len(als))
			}
		}
	}
}

func hasAnyTime(tu *gtfs.TripUpdate) bool {
	for _, s := range tu.GetStopTimeUpdate() {
		if s.GetDeparture().Time != nil || s.GetArrival().Time != nil {
			return true
		}
	}
	return false
}

// medianFromBindings recomputes the delay with the generated types, reading the
// realcity extension from the unknown fields.
func medianFromBindings(tu *gtfs.TripUpdate) (int64, bool) {
	var delays []int64
	for _, s := range tu.GetStopTimeUpdate() {
		sched, ok := schedFromUnknown(s.ProtoReflect().GetUnknown())
		if !ok {
			continue
		}
		var est int64
		switch {
		case s.GetDeparture().Time != nil:
			est = s.GetDeparture().GetTime()
		case s.GetArrival().Time != nil:
			est = s.GetArrival().GetTime()
		default:
			continue
		}
		delays = append(delays, est-sched)
	}
	if len(delays) == 0 {
		return 0, false
	}
	for i := 1; i < len(delays); i++ {
		for j := i; j > 0 && delays[j] < delays[j-1]; j-- {
			delays[j], delays[j-1] = delays[j-1], delays[j]
		}
	}
	return delays[len(delays)/2], true
}

func schedFromUnknown(raw []byte) (int64, bool) {
	var dep, arr []byte
	_ = eachField(raw, func(f field) error {
		if f.num == extRealcity && f.wire == wireBytes {
			_ = eachField(f.b, func(ef field) error {
				switch {
				case ef.num == 1 && ef.wire == wireBytes:
					arr = ef.b
				case ef.num == 2 && ef.wire == wireBytes:
					dep = ef.b
				}
				return nil
			})
		}
		return nil
	})
	return firstTime(dep, arr)
}

func pick(ts *gtfs.TranslatedString, lang string) string {
	text := ""
	for _, tr := range ts.GetTranslation() {
		if tr.GetText() != "" && (tr.GetLanguage() == lang || text == "") {
			text = tr.GetText()
		}
	}
	return text
}

func FuzzDecode(f *testing.F) {
	for _, name := range []string{"trip_updates.pb", "vehicle_positions.pb", "alerts.pb"} {
		f.Add(fixture(f, name))
	}
	f.Add([]byte{0x12, 0x02, 0x1a, 0x00})
	f.Fuzz(func(t *testing.T, b []byte) {
		h := Handler{
			TripUpdate:      func(*TripUpdate) {},
			VehiclePosition: func(*VehiclePosition) {},
			Alert:           func(*Alert) {},
		}
		_, _ = Decode(b, h, Options{Language: "hu"})
		_, _ = HeaderTimestamp(b)
	})
}

// bigFeed concatenates the trip update fixture n times. Concatenated messages
// merge in protobuf, so the result is one feed with n times the entities.
func bigFeed(tb testing.TB, n int) []byte {
	return bytes.Repeat(fixture(tb, "trip_updates.pb"), n)
}

// benchFeed is GTFSRT_BENCH_FEED, or about 5 MB built from the fixture (the size
// of the Budapest feed at daytime).
func benchFeed(b *testing.B) []byte {
	if p := os.Getenv("GTFSRT_BENCH_FEED"); p != "" {
		data, err := os.ReadFile(p)
		if err != nil {
			b.Fatal(err)
		}
		return data
	}
	return bigFeed(b, 600)
}

// BenchmarkUnmarshalBindings is the reference: the generated bindings decode the
// whole feed into Go structs.
func BenchmarkUnmarshalBindings(b *testing.B) {
	data := benchFeed(b)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		var fm gtfs.FeedMessage
		if err := proto.Unmarshal(data, &fm); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeTripUpdates(b *testing.B) {
	data := benchFeed(b)
	h := Handler{TripUpdate: func(*TripUpdate) {}}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Decode(data, h, Options{}); err != nil {
			b.Fatal(err)
		}
	}
}
