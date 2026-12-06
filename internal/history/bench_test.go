package history

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"
)

// bigOverview builds a fixture-scale overview: 5 servers reporting the
// same 12 streams × 8 consumers (every replica duplicates every
// resource), like a mid-size production cluster's JSZ replies.
func bigOverview() []byte {
	var replies []byte
	for s := range 5 {
		var streams []byte
		for st := range 12 {
			var consumers []byte
			for c := range 8 {
				consumers = append(consumers, []byte(fmt.Sprintf(
					`{"name":"consumer-%d","created":"2026-01-01T00:00:00Z","num_pending":%d,"num_ack_pending":%d,"cluster":{"leader":"srv-0"}}`,
					c, st*10+c, c))...)
				consumers = append(consumers, ',')
			}
			consumers = consumers[:len(consumers)-1]
			streams = append(streams, []byte(fmt.Sprintf(
				`{"name":"stream-%d","created":"2026-01-01T00:00:00Z","state":{"messages":%d,"bytes":%d},"cluster":{"leader":"srv-0"},"consumer_detail":[%s]}`,
				st, st*1000, st*1e6, consumers))...)
			streams = append(streams, ',')
		}
		streams = streams[:len(streams)-1]
		replies = append(replies, []byte(fmt.Sprintf(
			`{"server":{"name":"srv-%d"},"data":{"api":{"total":%d,"errors":1},"messages":%d,"bytes":%d,"streams":12,"consumers":96,"account_details":[{"name":"$G","stream_detail":[%s]}]}}`,
			s, s*1000, s*1e6, s*1e9, streams))...)
		if s < 4 {
			replies = append(replies, ',')
		}
	}
	return append(append([]byte{'['}, replies...), ']')
}

// BenchmarkRecord measures the per-tick extraction cost — the only work
// the feature adds to the refresh path, and it runs after the SSE
// broadcast.
func BenchmarkRecord(b *testing.B) {
	data := bigOverview()
	s := New(Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, nil)
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := range b.N {
		s.Record("bench", data, at.Add(time.Duration(i)*10*time.Second), "")
	}
}

// BenchmarkRecordFixture runs the same extraction over the recorded,
// anonymized production overview snapshot (frontend/demo/data) — the
// real payload shape and size (~380KB across 5 server replies).
func BenchmarkRecordFixture(b *testing.B) {
	data, err := os.ReadFile("../../frontend/demo/data/api/jsm/clusters/primary/overview.json")
	if err != nil {
		b.Skip("recorded fixture not available:", err)
	}
	s := New(Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, nil)
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := range b.N {
		s.Record("bench", data, at.Add(time.Duration(i)*10*time.Second), "")
	}
}

// TestHistoryMemoryBounds drives heavy resource churn through the store
// and asserts the caps hold, reporting the memory shape. Churn: every
// tick creates fresh consumers (like per-request ephemeral consumers),
// far more than the caps allow.
func TestHistoryMemoryBounds(t *testing.T) {
	opts := Options{
		Window:              15 * time.Minute,
		SamplePeriod:        10 * time.Second,
		MaxSamplesPerSeries: 720,
		MaxSeriesPerCluster: 1500,
		MaxSeriesTotal:      6000,
	}
	s := New(opts, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	// 300 ticks (50 minutes at 10s), 50 churned consumers per tick plus
	// 20 stable streams: 15,000 distinct consumer identities.
	for i := range 300 {
		data := churnOverview(i, 50, 20)
		s.Record("c1", data, base.Add(time.Duration(i)*10*time.Second), "")
	}

	var after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&after)

	s.mu.Lock()
	// Only stream and consumer series count against the cap; the
	// per-server and totals series are pinned.
	series := s.clusters["c1"].resources
	evicted := s.clusters["c1"].evicted
	var points int
	for _, se := range s.clusters["c1"].series {
		points += len(se.pts)
	}
	s.mu.Unlock()

	if series > opts.MaxSeriesPerCluster {
		t.Fatalf("capped series = %d, cap = %d", series, opts.MaxSeriesPerCluster)
	}
	heap := (float64(after.HeapAlloc) - float64(before.HeapAlloc)) / (1 << 20)
	t.Logf("churn: 15000 identities -> %d series kept, %d evicted, %d points", series, evicted, points)
	t.Logf("heap delta after GC: %.1f MiB (cap %d series/cluster, %d total, %d samples/series)",
		heap, opts.MaxSeriesPerCluster, opts.MaxSeriesTotal, opts.MaxSamplesPerSeries)
}

// churnOverview builds one tick with nStreams stable streams and nConsumers
// freshly-named consumers (identity = tick index), on every server.
func churnOverview(tick, nConsumers, nStreams int) []byte {
	var streams []byte
	for st := range nStreams {
		var consumers []byte
		for c := range nConsumers {
			consumers = append(consumers, []byte(fmt.Sprintf(
				`{"name":"tmp-%d-%d","created":"2026-01-01T00:00:00Z","num_pending":1,"num_ack_pending":0}`, tick, c))...)
			consumers = append(consumers, ',')
		}
		consumers = consumers[:len(consumers)-1]
		streams = append(streams, []byte(fmt.Sprintf(
			`{"name":"stream-%d","created":"2026-01-01T00:00:00Z","state":{"messages":%d,"bytes":%d},"consumer_detail":[%s]}`,
			st, st*1000, st*1e6, consumers))...)
		streams = append(streams, ',')
	}
	streams = streams[:len(streams)-1]
	return []byte(fmt.Sprintf(
		`[{"server":{"name":"srv-0"},"data":{"api":{"total":%d,"errors":0},"messages":1,"bytes":1,"streams":%d,"consumers":%d,"account_details":[{"name":"$G","stream_detail":[%s]}]}}]`,
		tick, nStreams, nStreams*nConsumers, streams))
}
