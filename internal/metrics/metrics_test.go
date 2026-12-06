package metrics

import (
	"errors"
	"testing"
	"time"
)

func gauge(t *testing.T, m *Metrics, name string) float64 {
	t.Helper()
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == name {
			return f.GetMetric()[0].GetGauge().GetValue()
		}
	}
	t.Fatalf("metric %s not found", name)
	return 0
}

func TestOpenCounters(t *testing.T) {
	m := New("test")
	closeStream := m.StreamOpened()
	closeTap := m.TapOpened()
	m.TapOpened()()
	if got := gauge(t, m, "cheshmhayash_overview_sse_streams_open"); got != 1 {
		t.Fatalf("sse_streams_open = %v, want 1", got)
	}
	if got := gauge(t, m, "cheshmhayash_tap_open"); got != 1 {
		t.Fatalf("tap_open = %v, want 1", got)
	}
	closeStream()
	closeTap()
	if got := gauge(t, m, "cheshmhayash_overview_sse_streams_open"); got != 0 {
		t.Fatalf("sse_streams_open = %v after close, want 0", got)
	}
	if got := gauge(t, m, "cheshmhayash_tap_open"); got != 0 {
		t.Fatalf("tap_open = %v after close, want 0", got)
	}
}

func TestRefreshFailures(t *testing.T) {
	m := New("test")
	m.ObserveRefresh("c1", time.Millisecond, nil)
	m.ObserveRefresh("c1", time.Millisecond, errors.New("timeout"))
	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		switch f.GetName() {
		case "cheshmhayash_overview_refresh_failures_total":
			if v := f.GetMetric()[0].GetCounter().GetValue(); v != 1 {
				t.Fatalf("refresh_failures_total = %v, want 1", v)
			}
		case "cheshmhayash_overview_refresh_duration_seconds":
			if n := f.GetMetric()[0].GetHistogram().GetSampleCount(); n != 2 {
				t.Fatalf("refresh_duration samples = %d, want 2", n)
			}
		}
	}
}

// Every method is a no-op on a nil *Metrics, so callers need no guard.
func TestNilMetrics(t *testing.T) {
	var m *Metrics
	m.ObserveRefresh("c1", time.Second, nil)
	m.StreamOpened()()
	m.TapOpened()()
	m.NotifySent("slack")
	m.NotifyFailed("slack")
	m.NotifyDropped("slack")
	if m.Handler() == nil {
		t.Fatal("nil Metrics must still give a handler")
	}
}
