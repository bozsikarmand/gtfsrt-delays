package gtfsrt

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	wireVarint = 0
	wire64     = 1
	wireBytes  = 2
	wire32     = 5
)

// ErrTruncated is returned when a message ends in the middle of a field.
var ErrTruncated = errors.New("gtfsrt: truncated message")

// field is one protobuf field. Length-delimited values point into the input.
type field struct {
	num  uint64
	wire uint64
	u    uint64
	b    []byte
}

// readField reads the field that starts at b[pos] and returns the position after it.
func readField(b []byte, pos int) (field, int, error) {
	tag, n := binary.Uvarint(b[pos:])
	if n <= 0 {
		return field{}, 0, ErrTruncated
	}
	pos += n
	f := field{num: tag >> 3, wire: tag & 7}
	switch f.wire {
	case wireVarint:
		v, n := binary.Uvarint(b[pos:])
		if n <= 0 {
			return f, 0, ErrTruncated
		}
		f.u = v
		pos += n
	case wire64:
		if len(b)-pos < 8 {
			return f, 0, ErrTruncated
		}
		f.u = binary.LittleEndian.Uint64(b[pos:])
		pos += 8
	case wireBytes:
		l, n := binary.Uvarint(b[pos:])
		if n <= 0 {
			return f, 0, ErrTruncated
		}
		pos += n
		if l > uint64(len(b)-pos) {
			return f, 0, ErrTruncated
		}
		f.b = b[pos : pos+int(l)]
		pos += int(l)
	case wire32:
		if len(b)-pos < 4 {
			return f, 0, ErrTruncated
		}
		f.u = uint64(binary.LittleEndian.Uint32(b[pos:]))
		pos += 4
	default:
		return f, 0, fmt.Errorf("gtfsrt: unsupported wire type %d", f.wire)
	}
	return f, pos, nil
}

// eachField calls fn for every field of a message and stops at the first error.
func eachField(b []byte, fn func(f field) error) error {
	for pos := 0; pos < len(b); {
		f, next, err := readField(b, pos)
		if err != nil {
			return err
		}
		if err := fn(f); err != nil {
			return err
		}
		pos = next
	}
	return nil
}

// eventTime returns StopTimeEvent.time (field 2).
func eventTime(b []byte) (int64, bool) {
	for pos := 0; pos < len(b); {
		f, next, err := readField(b, pos)
		if err != nil {
			return 0, false
		}
		if f.num == 2 && f.wire == wireVarint {
			return int64(f.u), true
		}
		pos = next
	}
	return 0, false
}
