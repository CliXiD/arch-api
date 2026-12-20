package observability

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics holds the HTTP, impact and import metrics and the registry served on METRICS_ADDR.
type Metrics struct {
	Registry       *prometheus.Registry
	requests       *prometheus.CounterVec
	duration       *prometheus.HistogramVec
	impact         *prometheus.HistogramVec
	imports        *prometheus.CounterVec
	importDuration *prometheus.HistogramVec
}

// impactBuckets put edges at the 500 ms target and the 2 s limit of [NFR-005].
var impactBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10}

// importBuckets span a small team file to the largest push the 5 MB body allows.
var importBuckets = []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 30}

// NewMetrics registers the HTTP, impact and import metrics and the Go and process collectors.
func NewMetrics() *Metrics {
	labels := []string{"method", "route", "status"}
	m := &Metrics{
		Registry: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "HTTP requests by method, route template and status.",
		}, labels),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "HTTP request duration by method, route template and status.",
			Buckets: prometheus.DefBuckets,
		}, labels),
		impact: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "arch_impact_query_duration_seconds",
			Help:    "Duration of impact computations by direction and outcome.",
			Buckets: impactBuckets,
		}, []string{"direction", "outcome"}),
		imports: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "arch_imports_total",
			Help: "YAML imports by outcome and dry run.",
		}, []string{"outcome", "dry_run"}),
		importDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "arch_import_duration_seconds",
			Help:    "Duration of YAML imports (parse and transaction) by outcome and dry run.",
			Buckets: importBuckets,
		}, []string{"outcome", "dry_run"}),
	}
	m.Registry.MustRegister(
		m.requests,
		m.duration,
		m.impact,
		m.imports,
		m.importDuration,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return m
}

// Middleware records every request under its route template, or "unmatched".
func (m *Metrics) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		values := []string{c.Request.Method, Route(c), strconv.Itoa(c.Writer.Status())}
		m.requests.WithLabelValues(values...).Inc()
		m.duration.WithLabelValues(values...).Observe(time.Since(start).Seconds())
	}
}

// ObserveImpact records one impact computation. direction is "up", "down" or, for any other value,
// "both"; outcome is "error" when the computation failed and "ok" otherwise.
func (m *Metrics) ObserveImpact(direction string, failed bool, elapsed time.Duration) {
	if direction != "up" && direction != "down" {
		direction = "both"
	}
	outcome := "ok"
	if failed {
		outcome = "error"
	}
	m.impact.WithLabelValues(direction, outcome).Observe(elapsed.Seconds())
}

// ObserveImport records one YAML import. outcome is "ok", "invalid" (the stream failed its checks)
// or "error"; any other value is recorded as "error". No label holds model data ([NFR-001]).
func (m *Metrics) ObserveImport(outcome string, dryRun bool, elapsed time.Duration) {
	if outcome != "ok" && outcome != "invalid" {
		outcome = "error"
	}
	values := []string{outcome, strconv.FormatBool(dryRun)}
	m.imports.WithLabelValues(values...).Inc()
	m.importDuration.WithLabelValues(values...).Observe(elapsed.Seconds())
}

// Handler serves the registry in the Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{Registry: m.Registry})
}

// RegisterPool adds the pgxpool gauges, read from pool.Stat() on every scrape.
func (m *Metrics) RegisterPool(pool *pgxpool.Pool) {
	m.Registry.MustRegister(poolCollector{stat: pool.Stat})
}

// PoolStat is the subset of *pgxpool.Stat the collector reads.
type PoolStat interface {
	AcquiredConns() int32
	IdleConns() int32
	TotalConns() int32
	MaxConns() int32
}

var (
	poolAcquired = prometheus.NewDesc("db_pool_acquired_connections", "Connections currently acquired from the pool.", nil, nil)
	poolIdle     = prometheus.NewDesc("db_pool_idle_connections", "Idle connections in the pool.", nil, nil)
	poolTotal    = prometheus.NewDesc("db_pool_total_connections", "Total connections in the pool.", nil, nil)
	poolMax      = prometheus.NewDesc("db_pool_max_connections", "Maximum size of the pool.", nil, nil)
)

type poolCollector struct {
	stat func() *pgxpool.Stat
}

func (poolCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- poolAcquired
	ch <- poolIdle
	ch <- poolTotal
	ch <- poolMax
}

func (p poolCollector) Collect(ch chan<- prometheus.Metric) {
	collectPool(p.stat(), ch)
}

func collectPool(s PoolStat, ch chan<- prometheus.Metric) {
	ch <- prometheus.MustNewConstMetric(poolAcquired, prometheus.GaugeValue, float64(s.AcquiredConns()))
	ch <- prometheus.MustNewConstMetric(poolIdle, prometheus.GaugeValue, float64(s.IdleConns()))
	ch <- prometheus.MustNewConstMetric(poolTotal, prometheus.GaugeValue, float64(s.TotalConns()))
	ch <- prometheus.MustNewConstMetric(poolMax, prometheus.GaugeValue, float64(s.MaxConns()))
}
