// Package metrics gives Prometheus the S3 requests the gateway answers, with
// their times, the abandoned uploads it aborts, and when the state was last
// backed up. Requests are labelled by HTTP method and by the kind of resource
// the path names, not by S3 action; docs/architecture.md section 8 says why.
// Nothing names a bucket or a key.
package metrics

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics holds the numbers since the process started.
type Metrics struct {
	// AbortedUploads counts the multipart uploads the server aborted as abandoned (requirement S2).
	AbortedUploads prometheus.Counter
	// BackupSuccess is when a backup of the state directory was last written.
	BackupSuccess prometheus.Gauge

	reg      *prometheus.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	bytesIn  *prometheus.CounterVec
	bytesOut *prometheus.CounterVec
}

// New makes the metrics, with the Go runtime's and the process's own.
func New() *Metrics {
	labels := []string{"method", "kind"}
	m := &Metrics{
		AbortedUploads: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "os3q_s3_abandoned_uploads_aborted_total",
			Help: "Multipart uploads the server aborted because no part had reached them for -abort-uploads-after.",
		}),
		BackupSuccess: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "os3q_backup_last_success_timestamp_seconds",
			Help: "When a backup of the state directory was last written, in Unix seconds; 0 since the start until one is.",
		}),
		reg: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "os3q_s3_requests_total",
			Help: "S3 requests answered, by HTTP method, resource kind (service, bucket, object) and status code.",
		}, []string{"method", "kind", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "os3q_s3_request_duration_seconds",
			Help: "Time from a request reaching the S3 handlers to its response being ready to send; a streamed body is sent after.",
			// 0.5 ms to 16 s: a HEAD or small GET on a NAS took about 1 ms (measured before public release).
			Buckets: prometheus.ExponentialBuckets(0.0005, 2, 16),
		}, labels),
		bytesIn: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "os3q_s3_request_body_bytes_total",
			Help: "Request body bytes, as each request's Content-Length states them.",
		}, labels),
		bytesOut: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "os3q_s3_response_body_bytes_total",
			Help: "Response body bytes sent: a streamed body's Content-Length, otherwise the body's length; 0 for HEAD, which sends no body.",
		}, labels),
	}
	m.reg.MustRegister(m.AbortedUploads, m.BackupSuccess, m.requests, m.duration, m.bytesIn, m.bytesOut,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// Observe is a fiber middleware for the S3 server: it counts and times each request.
func (m *Metrics) Observe(c fiber.Ctx) error {
	start := time.Now()
	method, k := c.Method(), kind(c.Path())
	// Kept for an error or a panic: versitygw answers both with 500.
	code := http.StatusInternalServerError
	defer func() {
		m.requests.WithLabelValues(method, k, strconv.Itoa(code)).Inc()
		m.duration.WithLabelValues(method, k).Observe(time.Since(start).Seconds())
		m.bytesIn.WithLabelValues(method, k).Add(float64(max(c.Request().Header.ContentLength(), 0)))
		out := 0 // fasthttp sends no body for HEAD, whatever the handler set (an error's XML)
		switch {
		case method == fiber.MethodHead:
		case c.Response().IsBodyStream():
			// Body() would read the stream (an object) into memory.
			out = max(c.Response().Header.ContentLength(), 0)
		default:
			out = len(c.Response().Body())
		}
		m.bytesOut.WithLabelValues(method, k).Add(float64(out))
	}()
	err := c.Next()
	if err == nil {
		code = c.Response().StatusCode()
	}
	return err
}

// Handler serves the metrics in Prometheus's text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// kind names what a path-style request is about: the service, a bucket or an object.
func kind(path string) string {
	bucket, key, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	switch {
	case bucket == "":
		return "service"
	case key == "":
		return "bucket"
	}
	return "object"
}
