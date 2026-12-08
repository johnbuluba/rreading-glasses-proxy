package proxy

import "github.com/prometheus/client_golang/prometheus"

type metrics struct {
	requests      *prometheus.CounterVec
	duration      *prometheus.HistogramVec
	attempts      *prometheus.CounterVec
	cooldown      *prometheus.GaugeVec
	cacheOps      *prometheus.CounterVec
	publicInflght prometheus.Gauge
}

func newMetrics(reg prometheus.Registerer) (*metrics, error) {
	m := &metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rrgp_requests_total",
			Help: "Client requests by method, answering source and status code.",
		}, []string{"method", "source", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "rrgp_request_duration_seconds",
			Help:    "Client request duration by answering source.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 45, 60},
		}, []string{"source"}),
		attempts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rrgp_upstream_attempts_total",
			Help: "Upstream attempts by upstream host and outcome (ok, fallback_status, timeout, error, skipped_cooldown, id_mismatch, skipped_author_refresh).",
		}, []string{"upstream", "outcome"}),
		cooldown: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "rrgp_upstream_cooldown",
			Help: "1 while a local upstream is skipped after repeated failures.",
		}, []string{"upstream"}),
		cacheOps: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rrgp_cache_operations_total",
			Help: "Cache operations (get, set) by result (hit, miss, stored, skipped, error).",
		}, []string{"op", "result"}),
		publicInflght: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rrgp_public_inflight",
			Help: "Requests currently in flight to the public instance.",
		}),
	}
	for _, c := range []prometheus.Collector{m.requests, m.duration, m.attempts, m.cooldown, m.cacheOps, m.publicInflght} {
		if err := reg.Register(c); err != nil {
			return nil, err
		}
	}
	return m, nil
}
