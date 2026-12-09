package gtfsrt

import (
	"errors"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

// msg builds protobuf messages for tests.
type msg []byte

func (m msg) bytes(num protowire.Number, v []byte) msg {
	m = protowire.AppendTag(m, num, protowire.BytesType)
	return protowire.AppendBytes(m, v)
}

func (m msg) str(num protowire.Number, s string) msg { return m.bytes(num, []byte(s)) }

func (m msg) varint(num protowire.Number, v uint64) msg {
	m = protowire.AppendTag(m, num, protowire.VarintType)
	return protowire.AppendVarint(m, v)
}

func (m msg) fixed32(num protowire.Number, v uint32) msg {
	m = protowire.AppendTag(m, num, protowire.Fixed32Type)
	return protowire.AppendFixed32(m, v)
}

func event(t int64) msg { return msg(nil).varint(2, uint64(t)) }

// stu builds a StopTimeUpdate with an estimated departure and, if sched != 0, a
// scheduled departure in the realcity extension.
func stu(seq uint64, stop string, est, sched int64) msg {
	m := msg(nil).varint(1, seq).bytes(3, event(est)).str(4, stop)
	if sched != 0 {
		m = m.bytes(extRealcity, msg(nil).bytes(2, event(sched)))
	}
	return m
}

func tripUpdate(trip, route, date string, stus ...msg) msg {
	m := msg(nil).bytes(1, msg(nil).str(1, trip).str(3, date).str(5, route))
	for _, s := range stus {
		m = m.bytes(2, s)
	}
	return m.bytes(3, msg(nil).str(1, "V1"))
}

func feedOf(ts uint64, entities ...msg) []byte {
	m := msg(nil).bytes(1, msg(nil).str(1, "2.0").varint(3, ts))
	for _, e := range entities {
		m = m.bytes(2, e)
	}
	return m
}

func collect(t *testing.T, b []byte) ([]*TripUpdate, []*VehiclePosition, []*Alert, Result) {
	t.Helper()
	var tus []*TripUpdate
	var vps []*VehiclePosition
	var als []*Alert
	res, err := Decode(b, Handler{
		TripUpdate:      func(tu *TripUpdate) { tus = append(tus, tu) },
		VehiclePosition: func(vp *VehiclePosition) { vps = append(vps, vp) },
		Alert:           func(a *Alert) { als = append(als, a) },
	}, Options{Language: "hu"})
	if err != nil {
		t.Fatal(err)
	}
	return tus, vps, als, res
}

func TestDelayIsMedianOfScheduledStops(t *testing.T) {
	b := feedOf(1700000000, msg(nil).str(1, "e1").bytes(3, tripUpdate("T1", "R1", "20261201",
		stu(1, "S1", 1000, 900),  // +100
		stu(2, "S2", 2000, 2000), // 0
		stu(3, "S3", 3300, 3000), // +300
		stu(4, "S4", 4000, 0),    // no schedule: ignored
	)))
	tus, _, _, res := collect(t, b)
	if res.Timestamp != 1700000000 || res.Entities != 1 {
		t.Fatalf("result %+v", res)
	}
	if len(tus) != 1 {
		t.Fatalf("%d trip updates", len(tus))
	}
	tu := tus[0]
	if !tu.HasDelay || tu.Delay != 100 {
		t.Errorf("delay = %d (%v), want 100", tu.Delay, tu.HasDelay)
	}
	if tu.TripID != "T1" || tu.RouteID != "R1" || tu.StartDate != "20261201" || tu.VehicleID != "V1" {
		t.Errorf("ids %+v", tu)
	}
	if len(tu.StopDelays) != 3 || tu.StopDelays[2] != (StopDelay{"S3", 300}) {
		t.Errorf("stop delays %+v", tu.StopDelays)
	}
}

func TestStopDelaysOnlyFromOneMinute(t *testing.T) {
	b := feedOf(1, msg(nil).bytes(3, tripUpdate("T1", "R1", "20261201", stu(1, "S1", 1059, 1000))))
	tus, _, _, _ := collect(t, b)
	if tus[0].Delay != 59 || tus[0].StopDelays != nil {
		t.Errorf("got %+v", tus[0])
	}
}

func TestArrivalUsedWithoutDeparture(t *testing.T) {
	s := msg(nil).varint(1, 1).bytes(2, event(1300)).str(4, "S1").
		bytes(extRealcity, msg(nil).bytes(1, event(1000)))
	tus, _, _, _ := collect(t, feedOf(1, msg(nil).bytes(3, tripUpdate("T1", "", "20261201", s))))
	if tus[0].Delay != 300 {
		t.Errorf("delay = %d, want 300", tus[0].Delay)
	}
}

func TestPendingWithoutSchedule(t *testing.T) {
	b := feedOf(1, msg(nil).bytes(3, tripUpdate("T9", "R9", "20261201", stu(4, "S1", 5000, 0), stu(5, "S2", 6000, 0))))
	tus, _, _, _ := collect(t, b)
	tu := tus[0]
	if tu.HasDelay || tu.Pending == nil {
		t.Fatalf("got %+v", tu)
	}
	if *tu.Pending != (Pending{StopSeq: 4, HasStopSeq: true, Estimate: 5000}) {
		t.Errorf("pending %+v", *tu.Pending)
	}
}

func TestTripWithoutTimesIsDropped(t *testing.T) {
	b := feedOf(1, msg(nil).bytes(3, tripUpdate("T1", "R1", "", msg(nil).varint(1, 1).str(4, "S1"))))
	tus, _, _, _ := collect(t, b)
	if len(tus) != 0 {
		t.Errorf("got %+v", tus)
	}
}

func TestVehiclePositionAndAlert(t *testing.T) {
	vp := msg(nil).bytes(1, msg(nil).str(1, "3010_X")).
		bytes(2, msg(nil).fixed32(1, 0x423C0000).fixed32(2, 0x41980000)). // 47.0, 19.0
		varint(5, 42).bytes(8, msg(nil).str(1, "BUS1"))
	noPos := msg(nil).bytes(1, msg(nil).str(1, "T2"))
	tr := func(text, lang string) msg { return msg(nil).bytes(1, msg(nil).str(1, text).str(2, lang)) }
	header := tr("Detour", "en").bytes(1, msg(nil).str(1, "Terelés").str(2, "hu"))
	alert := msg(nil).bytes(5, msg(nil).str(2, "R1")).bytes(5, msg(nil).str(5, "STOP")).bytes(5, msg(nil).str(2, "R2")).
		bytes(5, msg(nil).str(2, "R1").str(5, "STOP2")). // the same route again, for another stop
		bytes(10, header).bytes(11, tr("only English", "en"))
	_, vps, als, _ := collect(t, feedOf(1, msg(nil).bytes(4, vp), msg(nil).bytes(4, noPos), msg(nil).bytes(5, alert)))
	if len(vps) != 1 {
		t.Fatalf("%d positions, want 1 (no position: dropped)", len(vps))
	}
	if v := vps[0]; v.Lat != 47 || v.Lon != 19 || v.Timestamp != 42 || v.VehicleID != "BUS1" || RouteOf(v.TripID, v.RouteID) != "3010" {
		t.Errorf("position %+v", v)
	}
	if len(als) != 1 {
		t.Fatalf("%d alerts", len(als))
	}
	if a := als[0]; a.Header != "Terelés" || a.Description != "only English" || len(a.Routes) != 2 || a.Routes[1] != "R2" {
		t.Errorf("alert %+v", a)
	}
}

func TestRouteOf(t *testing.T) {
	for _, c := range []struct{ trip, route, want string }{
		{"T_1", "R", "R"},
		{"3010_123", "", "3010"},
		{"_123", "", "_123"},
		{"ABC", "", "ABC"},
		{"", "", ""},
	} {
		if got := RouteOf(c.trip, c.route); got != c.want {
			t.Errorf("RouteOf(%q, %q) = %q, want %q", c.trip, c.route, got, c.want)
		}
	}
}

func TestBadEntityIsSkipped(t *testing.T) {
	bad := msg(nil).bytes(3, []byte{0x0a, 0x05, 0x01}) // TripDescriptor longer than its message
	good := msg(nil).bytes(3, tripUpdate("T1", "R1", "20261201", stu(1, "S", 10, 0+5)))
	tus, _, _, res := collect(t, feedOf(1, bad, good))
	if res.Entities != 2 || res.Skipped != 1 || len(tus) != 1 {
		t.Errorf("result %+v, %d trip updates", res, len(tus))
	}
}

func TestTruncatedFeed(t *testing.T) {
	b := feedOf(7, msg(nil).bytes(3, tripUpdate("T1", "R1", "20261201", stu(1, "S", 10, 5))))
	res, err := Decode(b[:len(b)-3], Handler{}, Options{})
	if !errors.Is(err, ErrTruncated) {
		t.Errorf("err = %v, want ErrTruncated", err)
	}
	if res.Timestamp != 7 {
		t.Errorf("timestamp %d", res.Timestamp)
	}
}

func TestHeaderTimestamp(t *testing.T) {
	if ts, ok := HeaderTimestamp(feedOf(123)); !ok || ts != 123 {
		t.Errorf("got %d %v", ts, ok)
	}
	if _, ok := HeaderTimestamp(msg(nil).bytes(2, nil)); ok {
		t.Error("no header: want false")
	}
	if _, ok := HeaderTimestamp([]byte{0xff}); ok {
		t.Error("garbage: want false")
	}
}
