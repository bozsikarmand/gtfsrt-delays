package store

import (
	"context"
	"testing"
	"time"

	"github.com/bozsikarmand/gtfsrt-delays/internal/agg"
)

// After a restart the running hour starts again. A route seen only before the
// restart must not keep its old row: the network row would no longer be the sum
// of the route rows.
func TestSaveHourReplacesTheWholeHour(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hour := time.Date(2026, 12, 17, 22, 0, 0, 0, time.UTC)
	save := func(start time.Time, routes ...string) {
		t.Helper()
		m := agg.NewMinute()
		for _, r := range routes {
			m.AddResolved(r, 400)
		}
		h := agg.NewHour(start)
		h.Add(m)
		if err := st.SaveHour(ctx, h.Result()); err != nil {
			t.Fatal(err)
		}
	}
	save(hour.Add(-time.Hour), "A", "B") // another hour, must stay
	save(hour, "A", "B")
	save(hour, "A") // after the restart

	for _, c := range []struct {
		hour  time.Time
		wantB int
		wantN int
	}{{hour.Add(-time.Hour), 1, 2}, {hour, 0, 1}} {
		end := c.hour.Add(time.Hour)
		b, err := st.RouteHours(ctx, "B", c.hour, end)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) != c.wantB {
			t.Errorf("%v: %d rows for B, want %d", c.hour, len(b), c.wantB)
		}
		a, err := st.RouteHours(ctx, "A", c.hour, end)
		if err != nil {
			t.Fatal(err)
		}
		net, err := st.NetworkHours(ctx, c.hour, end)
		if err != nil {
			t.Fatal(err)
		}
		sum := 0
		for _, r := range append(a, b...) {
			sum += r.N
		}
		if len(net) != 1 || net[0].N != c.wantN || sum != c.wantN {
			t.Errorf("%v: network %+v, routes sum %d, want %d", c.hour, net, sum, c.wantN)
		}
	}
}
