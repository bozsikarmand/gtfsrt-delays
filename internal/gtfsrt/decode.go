// Package gtfsrt decodes GTFS Realtime feeds in one pass, without building the full
// protobuf object tree. It reads only the fields a delay tracker needs, including
// the scheduled times that some feeds (BKK Budapest among them) send in the
// realcity extension (field 1006 of StopTimeUpdate) instead of the delay field.
package gtfsrt

import (
	"math"
	"slices"
)

// extRealcity is the StopTimeUpdate extension with scheduled_arrival (1) and
// scheduled_departure (2), both StopTimeEvent messages.
const extRealcity = 1006

// StopDelay is the delay at one stop of a trip, in seconds.
type StopDelay struct {
	StopID string
	Delay  int64
}

// Pending is a trip without a scheduled time in the feed. Its delay can be worked
// out from the static timetable.
type Pending struct {
	StopSeq    uint32
	HasStopSeq bool
	// Estimate is the estimated departure (or arrival) at the first stop time
	// update, in Unix seconds.
	Estimate int64
}

// TripUpdate is the part of a TripUpdate entity that the tracker uses.
type TripUpdate struct {
	TripID    string
	RouteID   string
	VehicleID string
	StartDate string // YYYYMMDD
	// Delay is the median of the per-stop delays (estimated minus scheduled
	// departure, arrival if there is no departure). Valid when HasDelay is set.
	Delay    int64
	HasDelay bool
	// StopDelays lists the per-stop delays; it is filled only when Delay >= 60.
	StopDelays []StopDelay
	// Pending is set when no stop has a scheduled time.
	Pending *Pending
}

// VehiclePosition is the part of a VehiclePosition entity that the tracker uses.
type VehiclePosition struct {
	TripID    string
	RouteID   string
	VehicleID string
	Lat, Lon  float32
	Timestamp uint64
}

// Alert is a service alert with the routes it affects.
type Alert struct {
	Routes      []string
	Header      string
	Description string
}

// Handler receives the decoded entities. Any of the fields may be nil.
type Handler struct {
	TripUpdate      func(*TripUpdate)
	VehiclePosition func(*VehiclePosition)
	Alert           func(*Alert)
}

// Options control decoding.
type Options struct {
	// Language picks the alert translation; the first translation is used when
	// there is none in this language.
	Language string
}

// Result summarises a decoded feed.
type Result struct {
	Timestamp uint64 // FeedHeader.timestamp, 0 if missing
	Entities  int
	// Skipped counts entities that could not be decoded; they do not stop the feed.
	Skipped int
}

// RouteOf returns the route of a trip: route_id if set, otherwise the part of the
// trip_id before the first underscore.
func RouteOf(tripID, routeID string) string {
	if routeID != "" {
		return routeID
	}
	for i := 0; i < len(tripID); i++ {
		if tripID[i] == '_' {
			if i > 0 {
				return tripID[:i]
			}
			break
		}
	}
	return tripID
}

// Decode reads a FeedMessage and passes each entity to h. A truncated feed returns
// the entities read so far together with ErrTruncated.
func Decode(b []byte, h Handler, opt Options) (Result, error) {
	var res Result
	var sc tripScratch
	for pos := 0; pos < len(b); {
		f, next, err := readField(b, pos)
		if err != nil {
			return res, err
		}
		pos = next
		switch {
		case f.num == 1 && f.wire == wireBytes:
			_ = eachField(f.b, func(hf field) error {
				if hf.num == 3 && hf.wire == wireVarint {
					res.Timestamp = hf.u
				}
				return nil
			})
		case f.num == 2 && f.wire == wireBytes:
			res.Entities++
			if err := decodeEntity(f.b, h, opt, &sc); err != nil {
				res.Skipped++
			}
		}
	}
	return res, nil
}

// HeaderTimestamp returns FeedHeader.timestamp without decoding the entities.
func HeaderTimestamp(b []byte) (uint64, bool) {
	for pos := 0; pos < len(b); {
		f, next, err := readField(b, pos)
		if err != nil {
			return 0, false
		}
		pos = next
		if f.num == 1 && f.wire == wireBytes {
			var ts uint64
			found := false
			_ = eachField(f.b, func(hf field) error {
				if hf.num == 3 && hf.wire == wireVarint {
					ts, found = hf.u, true
				}
				return nil
			})
			return ts, found
		}
	}
	return 0, false
}

func decodeEntity(b []byte, h Handler, opt Options, sc *tripScratch) error {
	return eachField(b, func(f field) error {
		if f.wire != wireBytes {
			return nil
		}
		switch {
		case f.num == 3 && h.TripUpdate != nil:
			tu, err := decodeTripUpdate(f.b, sc)
			if err != nil {
				return err
			}
			if tu != nil {
				h.TripUpdate(tu)
			}
		case f.num == 4 && h.VehiclePosition != nil:
			vp, err := decodeVehiclePosition(f.b)
			if err != nil {
				return err
			}
			if vp != nil {
				h.VehiclePosition(vp)
			}
		case f.num == 5 && h.Alert != nil:
			a, err := decodeAlert(f.b, opt.Language)
			if err != nil {
				return err
			}
			h.Alert(a)
		}
		return nil
	})
}

type stopTimeUpdate struct {
	stopID          []byte
	hasStop         bool
	stopSeq         uint32
	hasSeq          bool
	arrival, depart []byte
	delay           int64
	hasDelay        bool
}

func decodeStopTimeUpdate(b []byte) (stopTimeUpdate, error) {
	var s stopTimeUpdate
	var schedArr, schedDep []byte
	for pos := 0; pos < len(b); {
		f, next, err := readField(b, pos)
		if err != nil {
			return s, err
		}
		pos = next
		switch {
		case f.num == 1 && f.wire == wireVarint:
			s.stopSeq, s.hasSeq = uint32(f.u), true
		case f.wire != wireBytes:
		case f.num == 2:
			s.arrival = f.b
		case f.num == 3:
			s.depart = f.b
		case f.num == 4:
			s.stopID, s.hasStop = f.b, true
		case f.num == extRealcity:
			for ep := 0; ep < len(f.b); {
				ef, enext, err := readField(f.b, ep)
				if err != nil {
					return s, err
				}
				ep = enext
				if ef.wire == wireBytes {
					switch ef.num {
					case 1:
						schedArr = ef.b
					case 2:
						schedDep = ef.b
					}
				}
			}
		}
	}
	if sched, ok := firstTime(schedDep, schedArr); ok {
		if est, ok := firstTime(s.depart, s.arrival); ok {
			s.delay, s.hasDelay = est-sched, true
		}
	}
	return s, nil
}

// firstTime returns the time of a, or of b when a has none.
func firstTime(a, b []byte) (int64, bool) {
	if a != nil {
		if t, ok := eventTime(a); ok {
			return t, true
		}
	}
	if b != nil {
		return eventTime(b)
	}
	return 0, false
}

// tripScratch is reused between trip updates to avoid allocations.
type tripScratch struct {
	delays []int64
	stops  []stopTimeUpdate
}

func decodeTripUpdate(b []byte, sc *tripScratch) (*TripUpdate, error) {
	tu := &TripUpdate{}
	sc.delays, sc.stops = sc.delays[:0], sc.stops[:0]
	var first []byte

	for pos := 0; pos < len(b); {
		f, next, err := readField(b, pos)
		if err != nil {
			return nil, err
		}
		pos = next
		if f.wire != wireBytes {
			continue
		}
		switch f.num {
		case 1: // TripDescriptor
			for tp := 0; tp < len(f.b); {
				tf, tnext, err := readField(f.b, tp)
				if err != nil {
					return nil, err
				}
				tp = tnext
				if tf.wire != wireBytes {
					continue
				}
				switch tf.num {
				case 1:
					tu.TripID = string(tf.b)
				case 3:
					tu.StartDate = string(tf.b)
				case 5:
					tu.RouteID = string(tf.b)
				}
			}
		case 2: // StopTimeUpdate
			s, err := decodeStopTimeUpdate(f.b)
			if err != nil {
				return nil, err
			}
			if first == nil {
				first = f.b
			}
			if s.hasDelay {
				sc.delays = append(sc.delays, s.delay)
				if s.hasStop {
					sc.stops = append(sc.stops, s)
				}
			}
		case 3: // VehicleDescriptor
			for vp := 0; vp < len(f.b); {
				vf, vnext, err := readField(f.b, vp)
				if err != nil {
					return nil, err
				}
				vp = vnext
				if vf.num == 1 && vf.wire == wireBytes {
					tu.VehicleID = string(vf.b)
				}
			}
		}
	}

	if len(sc.delays) == 0 {
		if first == nil {
			return nil, nil
		}
		s, err := decodeStopTimeUpdate(first)
		if err != nil {
			return nil, err
		}
		est, ok := firstTime(s.depart, s.arrival)
		if !ok {
			return nil, nil
		}
		tu.Pending = &Pending{StopSeq: s.stopSeq, HasStopSeq: s.hasSeq, Estimate: est}
		return tu, nil
	}

	slices.Sort(sc.delays)
	tu.Delay, tu.HasDelay = sc.delays[len(sc.delays)/2], true
	if tu.Delay >= 60 {
		tu.StopDelays = make([]StopDelay, len(sc.stops))
		for i, s := range sc.stops {
			tu.StopDelays[i] = StopDelay{StopID: string(s.stopID), Delay: s.delay}
		}
	}
	return tu, nil
}

func decodeVehiclePosition(b []byte) (*VehiclePosition, error) {
	vp := &VehiclePosition{}
	hasPosition := false
	err := eachField(b, func(f field) error {
		switch {
		case f.num == 1 && f.wire == wireBytes:
			return eachField(f.b, func(tf field) error {
				if tf.wire == wireBytes {
					switch tf.num {
					case 1:
						vp.TripID = string(tf.b)
					case 5:
						vp.RouteID = string(tf.b)
					}
				}
				return nil
			})
		case f.num == 2 && f.wire == wireBytes:
			hasPosition = true
			return eachField(f.b, func(pf field) error {
				if pf.wire == wire32 {
					switch pf.num {
					case 1:
						vp.Lat = math.Float32frombits(uint32(pf.u))
					case 2:
						vp.Lon = math.Float32frombits(uint32(pf.u))
					}
				}
				return nil
			})
		case f.num == 5 && f.wire == wireVarint:
			vp.Timestamp = f.u
		case f.num == 8 && f.wire == wireBytes:
			return eachField(f.b, func(vf field) error {
				if vf.num == 1 && vf.wire == wireBytes {
					vp.VehicleID = string(vf.b)
				}
				return nil
			})
		}
		return nil
	})
	if err != nil || !hasPosition {
		return nil, err
	}
	return vp, nil
}

func decodeAlert(b []byte, lang string) (*Alert, error) {
	a := &Alert{}
	err := eachField(b, func(f field) error {
		if f.wire != wireBytes {
			return nil
		}
		var err error
		switch f.num {
		case 5: // EntitySelector; BKK sends one per stop, so a route can repeat
			err = eachField(f.b, func(ef field) error {
				if ef.num == 2 && ef.wire == wireBytes && !slices.Contains(a.Routes, string(ef.b)) {
					a.Routes = append(a.Routes, string(ef.b))
				}
				return nil
			})
		case 10:
			a.Header, err = translated(f.b, lang)
		case 11:
			a.Description, err = translated(f.b, lang)
		}
		return err
	})
	return a, err
}

// translated picks the translation in lang, or the first non-empty one.
func translated(b []byte, lang string) (string, error) {
	text := ""
	err := eachField(b, func(f field) error {
		if f.num != 1 || f.wire != wireBytes {
			return nil
		}
		var t, l []byte
		if err := eachField(f.b, func(tf field) error {
			if tf.wire == wireBytes {
				switch tf.num {
				case 1:
					t = tf.b
				case 2:
					l = tf.b
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if len(t) > 0 && (string(l) == lang || text == "") {
			text = string(t)
		}
		return nil
	})
	return text, err
}
