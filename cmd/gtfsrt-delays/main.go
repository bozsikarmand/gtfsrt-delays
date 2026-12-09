// Command gtfsrt-delays collects GTFS Realtime feeds every minute and serves
// per-route delay statistics over HTTP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the distroless image has no zoneinfo

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/bozsikarmand/gtfsrt-delays/internal/api"
	"github.com/bozsikarmand/gtfsrt-delays/internal/collector"
	"github.com/bozsikarmand/gtfsrt-delays/internal/feed"
	"github.com/bozsikarmand/gtfsrt-delays/internal/store"
)

var version = "dev"

func env(name, def string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return def
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gtfsrt-delays:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		dbPath     = flag.String("db", env("GTFSRT_DB", "gtfsrt.db"), "SQLite database file")
		listen     = flag.String("listen", env("GTFSRT_LISTEN", ":8080"), "HTTP listen address; empty disables the API")
		tuURL      = flag.String("trip-updates", env("GTFSRT_TRIP_UPDATES_URL", ""), "TripUpdates feed URL ({key} is replaced by GTFSRT_API_KEY)")
		vpURL      = flag.String("vehicle-positions", env("GTFSRT_VEHICLE_POSITIONS_URL", ""), "VehiclePositions feed URL")
		alURL      = flag.String("alerts", env("GTFSRT_ALERTS_URL", ""), "Alerts feed URL")
		staticURL  = flag.String("static", env("GTFSRT_STATIC_URL", ""), "static GTFS: zip URL, local zip or directory; empty disables the timetable lookup")
		tz         = flag.String("tz", env("GTFSRT_TZ", "Europe/Budapest"), "agency time zone")
		lang       = flag.String("lang", env("GTFSRT_LANG", "hu"), "preferred alert language")
		staticHour = flag.Int("static-hour", 3, "local hour of the daily static reload")
		once       = flag.Bool("once", false, "process one minute and exit")
		showVer    = flag.Bool("version", false, "print the version and exit")
	)
	flag.Parse()
	if *showVer {
		fmt.Println(version)
		return nil
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if *tuURL == "" && *vpURL == "" && *alURL == "" {
		return errors.New("no feed configured; set GTFSRT_TRIP_UPDATES_URL or -trip-updates")
	}
	loc, err := time.LoadLocation(*tz)
	if err != nil {
		return fmt.Errorf("time zone: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	metrics := collector.NewMetrics(reg)

	c := collector.New(collector.Config{
		Feeds: map[string]string{
			collector.TripUpdates:      *tuURL,
			collector.VehiclePositions: *vpURL,
			collector.Alerts:           *alURL,
		},
		StaticURL: *staticURL,
		Location:  loc,
		Language:  *lang,
	}, feed.NewFetcher(os.Getenv("GTFSRT_API_KEY")), st, metrics, log)

	staticClient := &http.Client{Timeout: 5 * time.Minute}
	if err := c.LoadStatic(ctx, staticClient, time.Now()); err != nil {
		log.Error("static timetable not loaded; pending trips are skipped until the next reload", "err", err)
	}

	if *once {
		if err := c.Tick(ctx, time.Now()); err != nil {
			return err
		}
		return c.Flush(ctx)
	}

	var srv *http.Server
	if *listen != "" {
		a := &api.Server{Store: st, Source: c, Location: loc, Stale: 5 * time.Minute, Log: log}
		srv = &http.Server{
			Addr:              *listen,
			Handler:           a.Handler(promhttp.HandlerFor(reg, promhttp.HandlerOpts{Registry: reg})),
			ReadHeaderTimeout: 5 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       2 * time.Minute,
		}
		go func() {
			log.Info("listening", "addr", *listen, "version", version)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("http server", "err", err)
				stop()
			}
		}()
	}

	go c.RunStatic(ctx, staticClient, *staticHour)
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				if n, err := st.Prune(ctx, now); err != nil {
					log.Error("prune", "err", err)
				} else if n > 0 {
					log.Info("pruned", "rows", n)
				}
			}
		}
	}()

	c.Run(ctx)

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if srv != nil {
		_ = srv.Shutdown(shutdownCtx)
	}
	return c.Flush(shutdownCtx)
}
