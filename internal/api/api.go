// Package api serves the stored statistics over HTTP as JSON.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/bozsikarmand/gtfsrt-delays/internal/gtfsrt"
	"github.com/bozsikarmand/gtfsrt-delays/internal/store"
)

// MaxRange is the longest period one request may ask for.
const MaxRange = 31 * 24 * time.Hour

// Source is what the API needs from the collector.
type Source interface {
	LastMinute() time.Time
	Alerts() []gtfsrt.Alert
}

// Server serves the API.
type Server struct {
	Store    *store.Store
	Source   Source
	Location *time.Location
	// Stale is how old the last minute may be before /healthz fails.
	Stale time.Duration
	Log   *slog.Logger
	Now   func() time.Time
}

// Handler returns the routes. metrics is mounted at /metrics when not nil.
func (s *Server) Handler(metrics http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /api/v1/now", s.now)
	mux.HandleFunc("GET /api/v1/routes/{route}/hours", s.routeHours)
	mux.HandleFunc("GET /api/v1/network/hours", s.networkHours)
	mux.HandleFunc("GET /api/v1/alerts", s.alerts)
	if metrics != nil {
		mux.Handle("GET /metrics", metrics)
	}
	return mux
}

func (s *Server) clock() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	body := map[string]any{"status": "ok"}
	status := http.StatusOK
	if err := s.Store.Ping(ctx); err != nil {
		body["status"], body["error"] = "error", "database unavailable"
		status = http.StatusServiceUnavailable
	}
	last := s.Source.LastMinute()
	if !last.IsZero() {
		body["last_minute"] = last
		age := s.clock().Sub(last)
		body["age_seconds"] = int(age.Seconds())
		if s.Stale > 0 && age > s.Stale && status == http.StatusOK {
			body["status"] = "stale"
			status = http.StatusServiceUnavailable
		}
	} else {
		body["status"] = "starting"
	}
	writeJSON(w, status, body)
}

func (s *Server) now(w http.ResponseWriter, r *http.Request) {
	t, rows, err := s.Store.LatestMinute(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if rows == nil {
		rows = []store.RouteStats{}
	}
	out := map[string]any{"routes": rows}
	if !t.IsZero() {
		out["minute"] = t
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) routeHours(w http.ResponseWriter, r *http.Request) {
	from, to, ok := s.period(w, r)
	if !ok {
		return
	}
	rows, err := s.Store.RouteHours(r.Context(), r.PathValue("route"), from, to)
	if err != nil {
		s.fail(w, err)
		return
	}
	if rows == nil {
		rows = []store.RouteStats{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"route": r.PathValue("route"), "from": from, "to": to, "hours": rows})
}

func (s *Server) networkHours(w http.ResponseWriter, r *http.Request) {
	from, to, ok := s.period(w, r)
	if !ok {
		return
	}
	rows, err := s.Store.NetworkHours(r.Context(), from, to)
	if err != nil {
		s.fail(w, err)
		return
	}
	if rows == nil {
		rows = []store.NetworkHour{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"from": from, "to": to, "hours": rows})
}

func (s *Server) alerts(w http.ResponseWriter, _ *http.Request) {
	type alert struct {
		Routes []string `json:"routes"`
		Header string   `json:"header"`
	}
	out := []alert{}
	for _, a := range s.Source.Alerts() {
		routes := a.Routes
		if routes == nil {
			routes = []string{}
		}
		out = append(out, alert{Routes: routes, Header: a.Header})
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": out})
}

// period reads ?date=YYYY-MM-DD (a local day) or ?from=&to= (RFC 3339).
// Without parameters it returns the current local day.
func (s *Server) period(w http.ResponseWriter, r *http.Request) (time.Time, time.Time, bool) {
	q := r.URL.Query()
	loc := s.Location
	if loc == nil {
		loc = time.UTC
	}
	bad := func(msg string) (time.Time, time.Time, bool) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return time.Time{}, time.Time{}, false
	}
	if q.Has("from") || q.Has("to") {
		from, err1 := time.Parse(time.RFC3339, q.Get("from"))
		to, err2 := time.Parse(time.RFC3339, q.Get("to"))
		if err1 != nil || err2 != nil {
			return bad("from and to must both be RFC 3339 times")
		}
		if !to.After(from) || to.Sub(from) > MaxRange {
			return bad("to must be after from, at most 31 days")
		}
		return from, to, true
	}
	day := s.clock().In(loc)
	if d := q.Get("date"); d != "" {
		t, err := time.ParseInLocation("2006-01-02", d, loc)
		if err != nil {
			return bad("date must be YYYY-MM-DD")
		}
		day = t
	}
	from := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
	return from, from.AddDate(0, 0, 1), true
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	if s.Log != nil {
		s.Log.Error("api", "err", err)
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
