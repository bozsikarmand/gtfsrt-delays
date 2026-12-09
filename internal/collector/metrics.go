package collector

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Metrics are the collector's Prometheus metrics.
type Metrics struct {
	Fetches       *prometheus.CounterVec
	FetchSeconds  *prometheus.HistogramVec
	FeedBytes     *prometheus.GaugeVec
	TickSeconds   prometheus.Histogram
	Observations  *prometheus.CounterVec
	Pending       *prometheus.CounterVec
	Skipped       prometheus.Counter
	LastMinute    prometheus.Gauge
	StaticTrips   prometheus.Gauge
	StaticLoads   *prometheus.CounterVec
	StoreFailures prometheus.Counter
}

// NewMetrics registers the metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	f := promauto.With(reg)
	return &Metrics{
		Fetches: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gtfsrt_fetches_total", Help: "Feed downloads by feed and outcome.",
		}, []string{"feed", "outcome"}),
		FetchSeconds: f.NewHistogramVec(prometheus.HistogramOpts{
			Name: "gtfsrt_fetch_seconds", Help: "Feed download time.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 20},
		}, []string{"feed"}),
		FeedBytes: f.NewGaugeVec(prometheus.GaugeOpts{
			Name: "gtfsrt_feed_bytes", Help: "Size of the last downloaded feed.",
		}, []string{"feed"}),
		TickSeconds: f.NewHistogram(prometheus.HistogramOpts{
			Name: "gtfsrt_tick_seconds", Help: "Time to fetch, decode and store one minute.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 30},
		}),
		Observations: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gtfsrt_delay_observations_total", Help: "Vehicle delays recorded, by source (feed or static).",
		}, []string{"source"}),
		Pending: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gtfsrt_pending_trips_total", Help: "Trips without a scheduled time, by result of the static lookup.",
		}, []string{"result"}),
		Skipped: f.NewCounter(prometheus.CounterOpts{
			Name: "gtfsrt_skipped_entities_total", Help: "Feed entities that could not be decoded.",
		}),
		LastMinute: f.NewGauge(prometheus.GaugeOpts{
			Name: "gtfsrt_last_minute_timestamp_seconds", Help: "Start of the last stored minute.",
		}),
		StaticTrips: f.NewGauge(prometheus.GaugeOpts{
			Name: "gtfsrt_static_trips", Help: "Trips in the static timetable index.",
		}),
		StaticLoads: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gtfsrt_static_loads_total", Help: "Static timetable loads by result.",
		}, []string{"result"}),
		StoreFailures: f.NewCounter(prometheus.CounterOpts{
			Name: "gtfsrt_store_failures_total", Help: "Failed database writes.",
		}),
	}
}
