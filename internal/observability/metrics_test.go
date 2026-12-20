package observability

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetricsMiddlewareUsesRouteTemplate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	m := NewMetrics()
	r := gin.New()
	r.Use(m.Middleware())
	r.GET("/things/:id", func(c *gin.Context) { c.Status(http.StatusOK) })

	for _, path := range []string{"/things/a", "/things/b", "/nope/secret-path"} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}

	assert.InDelta(t, 2, testutil.ToFloat64(m.requests.WithLabelValues("GET", "/things/:id", "200")), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(m.requests.WithLabelValues("GET", "unmatched", "404")), 0)

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	assert.Contains(t, body, "http_requests_total")
	assert.Contains(t, body, "http_request_duration_seconds_bucket")
	assert.Contains(t, body, "go_goroutines")
	assert.NotContains(t, body, "secret-path", "never the raw path")
}

func TestObserveImpact(t *testing.T) {
	m := NewMetrics()
	tests := []struct {
		direction string
		failed    bool
		label     string
		outcome   string
	}{
		{"up", false, "up", "ok"},
		{"down", false, "down", "ok"},
		{"both", false, "both", "ok"},
		{"up", true, "up", "error"},
		{"down", true, "down", "error"},
		{"both", true, "both", "error"},
		{"", false, "both", "ok"},
		{"sideways", true, "both", "error"},
	}
	for _, tt := range tests {
		t.Run(tt.direction+"/"+tt.outcome, func(t *testing.T) {
			before := testutil.CollectAndCount(m.impact)
			_, existed := impactSeries(t, m)[tt.label+"/"+tt.outcome]
			m.ObserveImpact(tt.direction, tt.failed, 300*time.Millisecond)
			series := impactSeries(t, m)
			require.Contains(t, series, tt.label+"/"+tt.outcome)
			if !existed {
				assert.Equal(t, before+1, testutil.CollectAndCount(m.impact), "one new series")
			} else {
				assert.Equal(t, before, testutil.CollectAndCount(m.impact), "no new series")
			}
		})
	}
	series := impactSeries(t, m)
	assert.Equal(t, map[string]uint64{
		"up/ok": 1, "down/ok": 1, "both/ok": 2, "up/error": 1, "down/error": 1, "both/error": 2,
	}, series, "no direction outside up, down and both")

	families, err := m.Registry.Gather()
	require.NoError(t, err)
	var found bool
	for _, f := range families {
		if f.GetName() != "arch_impact_query_duration_seconds" {
			continue
		}
		found = true
		for _, metric := range f.GetMetric() {
			var names []string
			for _, l := range metric.GetLabel() {
				names = append(names, l.GetName())
			}
			assert.Equal(t, []string{"direction", "outcome"}, names)
			var bounds []float64
			for _, b := range metric.GetHistogram().GetBucket() {
				bounds = append(bounds, b.GetUpperBound())
			}
			assert.Equal(t, []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10}, bounds)
		}
	}
	require.True(t, found)

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	assert.Contains(t, body, "# TYPE arch_impact_query_duration_seconds histogram")
	assert.Contains(t, body, `arch_impact_query_duration_seconds_bucket{direction="both",outcome="ok",le="0.1"}`)
	assert.Contains(t, body, `arch_impact_query_duration_seconds_bucket{direction="both",outcome="ok",le="5"}`)
}

// impactSeries returns the sample count of every impact series, keyed by "direction/outcome".
func impactSeries(t *testing.T, m *Metrics) map[string]uint64 {
	t.Helper()
	families, err := m.Registry.Gather()
	require.NoError(t, err)
	out := map[string]uint64{}
	for _, f := range families {
		if f.GetName() != "arch_impact_query_duration_seconds" {
			continue
		}
		for _, metric := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range metric.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			out[labels["direction"]+"/"+labels["outcome"]] = metric.GetHistogram().GetSampleCount()
		}
	}
	return out
}

func TestObserveImport(t *testing.T) {
	m := NewMetrics()
	m.ObserveImport("ok", false, 300*time.Millisecond)
	m.ObserveImport("ok", true, 2*time.Second)
	m.ObserveImport("invalid", false, 50*time.Millisecond)
	m.ObserveImport("error", false, time.Second)
	m.ObserveImport("prod/orders-api", false, time.Second)

	assert.InDelta(t, 1, testutil.ToFloat64(m.imports.WithLabelValues("ok", "false")), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(m.imports.WithLabelValues("ok", "true")), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(m.imports.WithLabelValues("invalid", "false")), 0)
	assert.InDelta(t, 2, testutil.ToFloat64(m.imports.WithLabelValues("error", "false")), 0, "any other outcome is error")
	assert.Equal(t, 4, testutil.CollectAndCount(m.imports), "no series outside ok, invalid and error")

	families, err := m.Registry.Gather()
	require.NoError(t, err)
	var found bool
	for _, f := range families {
		if f.GetName() != "arch_import_duration_seconds" {
			continue
		}
		found = true
		for _, metric := range f.GetMetric() {
			var bounds []float64
			for _, b := range metric.GetHistogram().GetBucket() {
				bounds = append(bounds, b.GetUpperBound())
			}
			assert.Equal(t, []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 30}, bounds)
		}
	}
	require.True(t, found)

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	assert.Contains(t, body, `arch_imports_total{dry_run="false",outcome="ok"} 1`)
	assert.Contains(t, body, `arch_import_duration_seconds_count{dry_run="true",outcome="ok"} 1`)
	assert.NotContains(t, body, "orders-api")
}

type fakeStat struct{}

func (fakeStat) AcquiredConns() int32 { return 1 }
func (fakeStat) IdleConns() int32     { return 2 }
func (fakeStat) TotalConns() int32    { return 3 }
func (fakeStat) MaxConns() int32      { return 4 }

func TestPoolGauges(t *testing.T) {
	ch := make(chan prometheus.Metric, 4)
	collectPool(fakeStat{}, ch)
	close(ch)
	var names []string
	for metric := range ch {
		names = append(names, metric.Desc().String())
	}
	require.Len(t, names, 4)
	joined := strings.Join(names, "\n")
	for _, name := range []string{"db_pool_acquired_connections", "db_pool_idle_connections", "db_pool_total_connections", "db_pool_max_connections"} {
		assert.Contains(t, joined, `"`+name+`"`)
	}
}
