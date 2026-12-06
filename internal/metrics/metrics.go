// Package metrics holds the Prometheus instrumentation of `serve`: the
// overview cache, the live connections of the API (SSE streams and taps)
// and the webhook notifier. The dashboard serves it at /metrics.
//
// A Metrics owns its own registry (not the global default) so the
// collectors are explicit and tests can build as many as they need. Every
// method is safe to call on a nil *Metrics, so a caller records
// unconditionally and a test that does not care passes nil.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const namespace = "cheshmhayash"

// Metrics is the dashboard's metric set plus the registry behind /metrics.
type Metrics struct {
	reg *prometheus.Registry

	refreshDuration *prometheus.HistogramVec
	refreshFailures *prometheus.CounterVec
	sseStreams      prometheus.Gauge
	taps            prometheus.Gauge
	notifySent      *prometheus.CounterVec
	notifyFailed    *prometheus.CounterVec
	notifyDropped   *prometheus.CounterVec
}

// New builds the metric set and registers it with the standard Go and
// process collectors and a build-info gauge.
func New(version string) *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		refreshDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "overview", Name: "refresh_duration_seconds",
			Help:    "Duration of one JetStream overview refresh ($SYS.REQ.SERVER.PING.JSZ) per cluster.",
			Buckets: prometheus.DefBuckets,
		}, []string{"cluster"}),
		refreshFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "overview", Name: "refresh_failures_total",
			Help: "Overview refreshes that failed, per cluster.",
		}, []string{"cluster"}),
		sseStreams: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "overview", Name: "sse_streams_open",
			Help: "Open /overview/stream server-sent-event connections.",
		}),
		taps: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "tap", Name: "open",
			Help: "Live taps that are streaming now.",
		}),
		notifySent: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "notify", Name: "sent_total",
			Help: "Advisory notifications a webhook accepted, per provider.",
		}, []string{"provider"}),
		notifyFailed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "notify", Name: "failed_total",
			Help: "Advisory notifications a webhook refused or that did not arrive, per provider.",
		}, []string{"provider"}),
		notifyDropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "notify", Name: "dropped_total",
			Help: "Advisory notifications dropped because the provider's queue was full, per provider.",
		}, []string{"provider"}),
	}

	buildInfo := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace, Name: "build_info",
		Help: "Build information; the value is always 1.",
	}, []string{"version"})
	buildInfo.WithLabelValues(version).Set(1)

	m.reg.MustRegister(
		m.refreshDuration,
		m.refreshFailures,
		m.sseStreams,
		m.taps,
		m.notifySent,
		m.notifyFailed,
		m.notifyDropped,
		buildInfo,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return m
}

// Handler serves the registry in the Prometheus text exposition format.
func (m *Metrics) Handler() http.Handler {
	if m == nil {
		return http.NotFoundHandler()
	}
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// Registry is the registry behind Handler, for tests that gather it.
func (m *Metrics) Registry() *prometheus.Registry { return m.reg }

// ObserveRefresh records one overview refresh of a cluster.
func (m *Metrics) ObserveRefresh(cluster string, d time.Duration, err error) {
	if m == nil {
		return
	}
	m.refreshDuration.WithLabelValues(cluster).Observe(d.Seconds())
	if err != nil {
		m.refreshFailures.WithLabelValues(cluster).Inc()
	}
}

// StreamOpened counts an open SSE stream; call the returned func when it
// closes.
func (m *Metrics) StreamOpened() func() {
	if m == nil {
		return func() {}
	}
	m.sseStreams.Inc()
	return m.sseStreams.Dec
}

// TapOpened counts a live tap; call the returned func when it ends.
func (m *Metrics) TapOpened() func() {
	if m == nil {
		return func() {}
	}
	m.taps.Inc()
	return m.taps.Dec
}

// NotifySent counts a notification a provider accepted.
func (m *Metrics) NotifySent(provider string) {
	if m != nil {
		m.notifySent.WithLabelValues(provider).Inc()
	}
}

// NotifyFailed counts a notification a provider did not accept.
func (m *Metrics) NotifyFailed(provider string) {
	if m != nil {
		m.notifyFailed.WithLabelValues(provider).Inc()
	}
}

// NotifyDropped counts a notification dropped on a full queue.
func (m *Metrics) NotifyDropped(provider string) {
	if m != nil {
		m.notifyDropped.WithLabelValues(provider).Inc()
	}
}
