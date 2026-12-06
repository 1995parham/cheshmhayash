package history

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"
)

// jsz builds ONE server's JSZ reply object. Streams are name →
// (messages, bytes); consumers ride on every stream with name →
// (pending, ackPending).
func jsz(server string, streams map[string][2]uint64, consumers map[string][2]uint64) []byte {
	type c struct {
		Name          string `json:"name"`
		Created       string `json:"created"`
		NumPending    uint64 `json:"num_pending"`
		NumAckPending uint64 `json:"num_ack_pending"`
		Cluster       *struct {
			Leader string `json:"leader"`
		} `json:"cluster,omitempty"`
	}
	type st struct {
		Name    string `json:"name"`
		Created string `json:"created"`
		State   struct {
			Messages uint64 `json:"messages"`
			Bytes    uint64 `json:"bytes"`
		} `json:"state"`
		ConsumerDetail []c `json:"consumer_detail,omitempty"`
		Cluster        *struct {
			Leader string `json:"leader"`
		} `json:"cluster,omitempty"`
	}
	type acct struct {
		Name         string `json:"name"`
		StreamDetail []st   `json:"stream_detail"`
	}
	type data struct {
		API struct {
			Total  uint64 `json:"total"`
			Errors uint64 `json:"errors"`
		} `json:"api"`
		Messages      uint64 `json:"messages"`
		Bytes         uint64 `json:"bytes"`
		Streams       int    `json:"streams"`
		Consumers     int    `json:"consumers"`
		AccountDetail []acct `json:"account_details"`
	}
	type reply struct {
		Server struct {
			Name string `json:"name"`
		} `json:"server"`
		Data data `json:"data"`
	}

	var r reply
	r.Server.Name = server
	r.Data.Streams = len(streams)
	r.Data.Consumers = len(consumers)
	var detail []st
	for name, vb := range streams {
		s := st{Name: name, Created: "2026-01-01T00:00:00Z"}
		s.State.Messages, s.State.Bytes = vb[0], vb[1]
		for cn, pv := range consumers {
			s.ConsumerDetail = append(s.ConsumerDetail, c{
				Name: cn, Created: "2026-01-01T00:00:00Z",
				NumPending: pv[0], NumAckPending: pv[1],
			})
		}
		detail = append(detail, s)
	}
	r.Data.AccountDetail = []acct{{Name: "$G", StreamDetail: detail}}
	b, err := json.Marshal(r)
	if err != nil {
		panic(err)
	}
	return b
}

// overview splices reply objects into the [reply, …] array the cache
// hands to Record.
func overview(replies ...[]byte) []byte {
	out := []byte("[")
	for i, r := range replies {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, r...)
	}
	return append(out, ']')
}

// withLeader stamps every stream and consumer in a reply with the given
// leader name.
func withLeader(reply []byte, leader string) []byte {
	return editReply(reply, func(s map[string]any) {
		s["cluster"] = map[string]any{"leader": leader}
		for _, ca := range s["consumer_detail"].([]any) {
			ca.(map[string]any)["cluster"] = map[string]any{"leader": leader}
		}
	})
}

// replaceCreated rewrites the created timestamp of every stream and
// consumer in a reply (simulating recreation).
func replaceCreated(reply []byte, created string) []byte {
	return editReply(reply, func(s map[string]any) {
		s["created"] = created
		for _, ca := range s["consumer_detail"].([]any) {
			ca.(map[string]any)["created"] = created
		}
	})
}

func editReply(reply []byte, editStream func(map[string]any)) []byte {
	var out map[string]any
	if err := json.Unmarshal(reply, &out); err != nil {
		panic(err)
	}
	d := out["data"].(map[string]any)
	for _, a := range d["account_details"].([]any) {
		for _, sa := range a.(map[string]any)["stream_detail"].([]any) {
			editStream(sa.(map[string]any))
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	return b
}

func TestFoldDedupsAcrossReplies(t *testing.T) {
	// Three servers report the same stream+consumer; only the leader's
	// copy counts.
	follower := jsz("srv-0", map[string][2]uint64{"orders": {10, 100}}, map[string][2]uint64{"billing": {1, 2}})
	leader := withLeader(jsz("srv-1", map[string][2]uint64{"orders": {42, 420}}, map[string][2]uint64{"billing": {7, 9}}), "srv-1")
	other := jsz("srv-2", map[string][2]uint64{"orders": {11, 111}}, map[string][2]uint64{"billing": {3, 4}})

	f, err := fold(overview(follower, leader, other))
	if err != nil {
		t.Fatal(err)
	}
	if f.replies != 3 {
		t.Fatalf("replies = %d, want 3", f.replies)
	}
	if len(f.streams) != 1 || len(f.consumers) != 1 || len(f.servers) != 3 {
		t.Fatalf("dedup failed: %d streams, %d consumers, %d servers",
			len(f.streams), len(f.consumers), len(f.servers))
	}
	if f.streams[0].msgs != 42 || f.streams[0].bytes != 420 {
		t.Fatalf("leader copy did not win: %+v", f.streams[0])
	}
	if f.consumers[0].pending != 7 || f.consumers[0].ackPending != 9 {
		t.Fatalf("consumer leader copy did not win: %+v", f.consumers[0])
	}
	// Totals count the resource once, not the per-replica sums.
	if f.totals.messages != 42 || f.totals.streams != 1 || f.totals.consumers != 1 {
		t.Fatalf("totals wrong: %+v", f.totals)
	}
}

func TestFoldFirstSeenFallbackWithoutLeader(t *testing.T) {
	a := jsz("srv-0", map[string][2]uint64{"orders": {10, 100}}, nil)
	b := jsz("srv-1", map[string][2]uint64{"orders": {42, 420}}, nil)

	f, err := fold(overview(a, b))
	if err != nil {
		t.Fatal(err)
	}
	if f.streams[0].msgs != 10 {
		t.Fatalf("first-seen copy should win without a leader: %+v", f.streams[0])
	}
}

func TestRecordAndReport(t *testing.T) {
	s := New(Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// 15 minutes of ticks: "billing" backlog grows +12/min (pending and
	// ack-pending each +6/min), "draining" shrinks.
	for i := range 91 {
		at := base.Add(time.Duration(i) * 10 * time.Second)
		data := overview(jsz("srv-0",
			map[string][2]uint64{"orders": {uint64(1000 + i*10), uint64(10000 + i*100)}},
			map[string][2]uint64{
				"billing":  {uint64(i), uint64(i)},
				"draining": {uint64(100 - i), 0},
			}))
		s.Record("c1", data, at, "")
	}

	now := base.Add(15 * time.Minute)
	rep, ok := s.Report("c1", now)
	if !ok {
		t.Fatal("report missing")
	}
	if len(rep.TopGrowth) == 0 {
		t.Fatal("expected ranked growth")
	}
	top := rep.TopGrowth[0]
	if top.Consumer != "billing" {
		t.Fatalf("top growth = %+v, want billing", top)
	}
	if top.BacklogPerMin < 11 || top.BacklogPerMin > 13 {
		t.Fatalf("backlog_per_min = %v, want ~12", top.BacklogPerMin)
	}
	if rep.Storage == nil || rep.Assets == nil {
		t.Fatal("totals series missing")
	}
	if rep.Assets.Labels != [2]string{"streams", "consumers"} {
		t.Fatalf("assets labels = %v", rep.Assets.Labels)
	}
	if !rep.Coverage.Complete {
		t.Fatalf("coverage should be complete: %+v", rep.Coverage)
	}

	// Detail endpoint: pending vs ack-pending trend.
	detail, ok := s.ConsumerSeries("c1", "$G", "orders", "billing", now)
	if !ok {
		t.Fatal("consumer series missing")
	}
	if detail.Backlog.Labels != [2]string{"num_pending", "num_ack_pending"} {
		t.Fatalf("labels = %v", detail.Backlog.Labels)
	}
	if len(detail.Backlog.Points) != 91 {
		t.Fatalf("points = %d, want 91", len(detail.Backlog.Points))
	}
	if detail.Growth == nil || detail.Growth.BacklogPerMin < 11 || detail.Growth.BacklogPerMin > 13 {
		t.Fatalf("detail growth = %+v, want ~12/min", detail.Growth)
	}

	// Stream storage trend.
	st, ok := s.StreamSeries("c1", "$G", "orders", now)
	if !ok {
		t.Fatal("stream series missing")
	}
	if st.Storage.Labels != [2]string{"messages", "bytes"} || len(st.Storage.Points) != 91 {
		t.Fatalf("stream storage wrong: %v %d pts", st.Storage.Labels, len(st.Storage.Points))
	}

	// Per-server API activity.
	servers, ok := s.AllServers("c1", now)
	if !ok || len(servers.Servers) != 1 {
		t.Fatalf("servers = %+v ok=%v", servers, ok)
	}
	if servers.Servers[0].Traffic.Available {
		t.Fatal("traffic must report the documented unavailability")
	}
	if servers.Servers[0].Traffic.Reason == "" {
		t.Fatal("traffic unavailability must carry a reason")
	}
}

func TestWindowTrimAndChurnCaps(t *testing.T) {
	s := New(Options{
		Window:              5 * time.Minute,
		SamplePeriod:        10 * time.Second,
		MaxSeriesPerCluster: 5,
		MaxSeriesTotal:      8,
	}, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// Resource churn: 20 distinct consumers pass through, each alive for
	// one tick only.
	for i := range 20 {
		at := base.Add(time.Duration(i) * 10 * time.Second)
		data := overview(jsz("srv-0", map[string][2]uint64{"orders": {uint64(i), 1}},
			map[string][2]uint64{fmt.Sprintf("c%d", i): {1, 1}}))
		s.Record("c1", data, at, "")
	}

	// Only stream and consumer series count against the cap; the
	// per-server and totals series are pinned.
	s.mu.Lock()
	ch := s.clusters["c1"]
	var n int
	for k := range ch.series {
		if k.Kind == KindStream || k.Kind == KindConsumer {
			n++
		}
	}
	evicted := ch.evicted
	s.mu.Unlock()

	if n > 5 {
		t.Fatalf("capped series = %d, want ≤ 5 (cap)", n)
	}
	// Churn alone no longer trips the cap: a consumer that is gone from
	// the next tick is dropped as deleted, before the cap is reached.
	if evicted != 0 {
		t.Fatalf("churn below the cap must not evict: %d evictions", evicted)
	}

	// A tick 20 minutes later: everything older than the 5m window is
	// trimmed, leaving only the new sample.
	later := base.Add(20 * time.Minute)
	s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}}, nil)), later, "")

	rep, _ := s.Report("c1", later)
	if rep.Storage == nil || len(rep.Storage.Points) != 1 {
		t.Fatalf("storage series must survive churn and be trimmed to the new sample: %+v", rep.Storage)
	}
	// With one sample so far the window is not fully observed, but no
	// eviction note may survive the churn.
	if rep.Coverage.EvictedSeries != 0 || slices.Contains(rep.Coverage.Notes, "series evicted by memory caps") {
		t.Fatalf("churn below the cap must leave no eviction note: %+v", rep.Coverage)
	}
}

// TestDeletedResourceLeavesTheReport pins the fix for stale series: a
// consumer or stream that is deleted stops being ranked and reported as
// current on the very next complete tick, instead of lingering for the
// rest of the window.
func TestDeletedResourceLeavesTheReport(t *testing.T) {
	s := New(Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// "stuck" grows fast for 5 ticks, "calm" is flat.
	growing := func(i uint64) map[string][2]uint64 {
		return map[string][2]uint64{"stuck": {i * 1000, 0}, "calm": {5, 0}}
	}
	for i := range uint64(5) {
		s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}}, growing(i))),
			base.Add(time.Duration(i)*10*time.Second), "")
	}
	now := base.Add(50 * time.Second)
	rep, _ := s.Report("c1", now)
	// Only "stuck" is ranked: "calm" is flat, and the rounding noise of
	// its fitted slope (~1e-15/min) must not pass as growth.
	if len(rep.TopGrowth) != 1 || rep.TopGrowth[0].Consumer != "stuck" {
		t.Fatalf("before deletion: top growth = %+v, want only stuck", rep.TopGrowth)
	}

	// stuck is deleted: the next ticks list only calm.
	for i := range 3 {
		s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}},
			map[string][2]uint64{"calm": {5, 0}})), now.Add(time.Duration(i)*10*time.Second), "")
	}
	now = now.Add(30 * time.Second)
	rep, _ = s.Report("c1", now)
	if len(rep.TopGrowth) != 0 {
		t.Fatalf("deleted consumer still ranked: %+v", rep.TopGrowth)
	}
	if _, ok := s.ConsumerSeries("c1", "$G", "orders", "stuck", now); ok {
		t.Fatal("deleted consumer must have no series")
	}
	// The surviving consumer keeps its whole history.
	calm, ok := s.ConsumerSeries("c1", "$G", "orders", "calm", now)
	if !ok || len(calm.Backlog.Points) != 8 {
		t.Fatalf("surviving consumer lost samples: ok=%v points=%d", ok, len(calm.Backlog.Points))
	}

	// Deleting the stream removes the stream series and its consumers.
	now = now.Add(10 * time.Second)
	s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"other": {1, 1}}, nil)), now, "")
	if _, ok := s.StreamSeries("c1", "$G", "orders", now); ok {
		t.Fatal("deleted stream must have no series")
	}
	if _, ok := s.ConsumerSeries("c1", "$G", "orders", "calm", now); ok {
		t.Fatal("consumer of a deleted stream must have no series")
	}
	if _, ok := s.StreamSeries("c1", "$G", "other", now); !ok {
		t.Fatal("new stream must have a series")
	}
}

// TestDeletedResourceKeptOnPartialTick bounds the deletion rule: when
// fewer servers answer than on the recent ticks, a resource missing from
// the replies may only be on a server that did not answer, so its series
// is kept until no full-size tick is left in replyBaseline.
func TestDeletedResourceKeptOnPartialTick(t *testing.T) {
	s := New(Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	one := func(server string, pending uint64) []byte {
		return jsz(server, map[string][2]uint64{"orders": {1, 1}},
			map[string][2]uint64{"c": {pending, 0}})
	}
	// Two servers answer, then only srv-0.
	for i := range 3 {
		s.Record("c1", overview(one("srv-0", uint64(i)), one("srv-1", uint64(i))),
			base.Add(time.Duration(i)*10*time.Second), "")
	}
	now := base.Add(40 * time.Second)
	s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}}, nil)), now, "")
	if _, ok := s.ConsumerSeries("c1", "$G", "orders", "c", now); !ok {
		t.Fatal("series dropped on a partial tick")
	}
	cov := s.Coverage("c1")
	if cov.PartialSamples != 1 {
		t.Fatalf("partial samples = %d, want 1", cov.PartialSamples)
	}

	// A tick where no server answered does not lower the baseline: the
	// next one-server tick is still partial and keeps the series.
	now = now.Add(10 * time.Second)
	s.Record("c1", overview(), now, "")
	now = now.Add(10 * time.Second)
	s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}}, nil)), now, "")
	if _, ok := s.ConsumerSeries("c1", "$G", "orders", "c", now); !ok {
		t.Fatal("series dropped after a tick with no replies")
	}

	// Once the last two-server tick (base+20s) is older than replyBaseline,
	// one server is the cluster's size: a tick without the consumer is
	// complete and drops it.
	now = base.Add(20*time.Second + replyBaseline + 10*time.Second)
	s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}}, nil)), now, "")
	if _, ok := s.ConsumerSeries("c1", "$G", "orders", "c", now); ok {
		t.Fatal("series must be dropped once the tick is complete")
	}
}

// TestCoverageRecovers pins the fix for sticky coverage flags: a server
// leaving the cluster, or a burst of evictions, degrades coverage only
// while the affected samples are inside the window.
func TestCoverageRecovers(t *testing.T) {
	// A 2-minute window at 10s: 12 ticks.
	s := New(Options{
		Window:              2 * time.Minute,
		SamplePeriod:        10 * time.Second,
		MaxSeriesPerCluster: 2,
	}, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	two := overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}}, nil),
		jsz("srv-1", map[string][2]uint64{"orders": {1, 1}}, nil))
	one := overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}}, nil))
	now := base
	tick := func(data []byte) {
		t.Helper()
		now = now.Add(10 * time.Second)
		s.Record("c1", data, now, "")
	}

	s.Record("c1", two, base, "") // 2 servers

	// srv-1 leaves for good. The one-server ticks are partial while the
	// two-server tick is within replyBaseline (6 ticks at 10s); later ones
	// compare with each other and are complete — the flag must not stick.
	for range 12 {
		tick(one)
	}
	want := int(replyBaseline / (10 * time.Second))
	if cov := s.Coverage("c1"); cov.PartialSamples != want {
		t.Fatalf("partial samples = %d, want %d (the ticks within replyBaseline of the loss)", cov.PartialSamples, want)
	}

	// A server joining back is not partial either.
	tick(two)
	if cov := s.Coverage("c1"); cov.PartialSamples != want {
		t.Fatalf("a server joining must not be partial: %+v", cov)
	}

	// Once the partial sample has left the window, coverage is complete.
	for range 11 {
		tick(two)
	}
	if cov := s.Coverage("c1"); cov.PartialSamples != 0 || !cov.Complete {
		t.Fatalf("coverage must recover after the window: %+v", cov)
	}

	// A burst of evictions: 4 consumers against a cap of 2, so every tick
	// evicts while they are present.
	busy := map[string][2]uint64{}
	for i := range 4 {
		busy[fmt.Sprintf("c%d", i)] = [2]uint64{1, 0}
	}
	for range 2 {
		tick(overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}}, busy)))
	}
	if cov := s.Coverage("c1"); cov.EvictedSeries == 0 || cov.Complete {
		t.Fatalf("evictions must be reported while recent: %+v", cov)
	}

	// Quiet again for longer than the window: the eviction count ages out,
	// and so do the partial samples of the one-server ticks that followed
	// the two-server ones (replyBaseline after them).
	for range 13 + want {
		tick(one)
	}
	if cov := s.Coverage("c1"); cov.EvictedSeries != 0 || !cov.Complete {
		t.Fatalf("evictions must age out with the window: %+v", cov)
	}
}

func TestResetDetection(t *testing.T) {
	s := New(Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// Resources recreated halfway: created timestamp changes at i=4.
	for i := range 9 {
		at := base.Add(time.Duration(i) * 10 * time.Second)
		data := overview(jsz("srv-0",
			map[string][2]uint64{"orders": {uint64(100 + i), 1}},
			map[string][2]uint64{"c": {uint64(i), 0}}))
		if i == 4 {
			data = overview(replaceCreated(jsz("srv-0",
				map[string][2]uint64{"orders": {uint64(100 + i), 1}},
				map[string][2]uint64{"c": {uint64(i), 0}}), "2026-06-01T00:00:00Z"))
		}
		s.Record("c1", data, at, "")
	}

	now := base.Add(90 * time.Second)
	detail, ok := s.ConsumerSeries("c1", "$G", "orders", "c", now)
	if !ok {
		t.Fatal("series missing")
	}
	if len(detail.Backlog.Resets) == 0 {
		t.Fatal("reset boundary not recorded")
	}
	// Growth must only span the post-reset incarnation.
	if detail.Growth == nil {
		t.Fatal("expected growth on the post-reset incarnation")
	}
	if !detail.Growth.Reset {
		t.Fatalf("growth must flag the reset: %+v", detail.Growth)
	}

	st, _ := s.StreamSeries("c1", "$G", "orders", now)
	if len(st.Storage.Resets) == 0 {
		t.Fatal("stream reset boundary not recorded")
	}
}

func TestCoverageCountsErrorsAndGaps(t *testing.T) {
	s := New(Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"a": {1, 1}}, nil)), base, "")
	s.Record("c1", nil, base.Add(10*time.Second), "nats timeout")
	// A >2-minute hole, then a tick with zero replies.
	s.Record("c1", []byte("[]"), base.Add(140*time.Second), "")

	cov := s.Coverage("c1")
	if cov.ErrorSamples != 1 {
		t.Fatalf("error samples = %d, want 1", cov.ErrorSamples)
	}
	if cov.Gaps != 1 {
		t.Fatalf("gaps = %d, want 1", cov.Gaps)
	}
	if cov.PartialSamples != 1 {
		t.Fatalf("partial samples = %d, want 1 (zero replies)", cov.PartialSamples)
	}
	if cov.Complete {
		t.Fatal("coverage with errors and gaps must not be complete")
	}
	if len(cov.Notes) == 0 {
		t.Fatal("notes must explain the incomplete coverage")
	}
}

// TestShrinkingBacklogNotRanked pins growth to the backlog total: a
// pending that falls faster than ack-pending rises is a shrinking backlog,
// and the parts keep their sign.
func TestShrinkingBacklogNotRanked(t *testing.T) {
	s := New(Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second}, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := range uint64(6) {
		// Per 10s tick: pending -500, ack-pending +2.
		s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}},
			map[string][2]uint64{"draining": {10_000 - i*500, i * 2}})), base.Add(time.Duration(i)*10*time.Second), "")
	}
	now := base.Add(60 * time.Second)
	rep, _ := s.Report("c1", now)
	if len(rep.TopGrowth) != 0 {
		t.Fatalf("a shrinking backlog is ranked as growing: %+v", rep.TopGrowth)
	}
	c, ok := s.ConsumerSeries("c1", "$G", "orders", "draining", now)
	if !ok || c.Growth == nil {
		t.Fatalf("consumer series = %+v, %v", c, ok)
	}
	if c.Growth.BacklogPerMin != 0 || c.Growth.PendingPerMin >= 0 || c.Growth.AckPendingPerMin <= 0 {
		t.Errorf("growth = %+v, want no backlog growth, falling pending, rising ack-pending", c.Growth)
	}
}

// TestOverCapKeepsHistory pins the cap rule: over max_series_per_cluster
// the series that already have history keep it, and new ones are refused,
// instead of every series being evicted and rebuilt with one point.
func TestOverCapKeepsHistory(t *testing.T) {
	s := New(Options{Window: 15 * time.Minute, SamplePeriod: 10 * time.Second, MaxSeriesPerCluster: 4}, nil)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	consumers := map[string][2]uint64{}
	for i := range 5 {
		consumers[fmt.Sprintf("c%d", i)] = [2]uint64{1, 0}
	}
	const ticks = 6
	for i := range ticks {
		growing := map[string][2]uint64{}
		for k := range consumers {
			growing[k] = [2]uint64{uint64(i * 100), 0}
		}
		s.Record("c1", overview(jsz("srv-0", map[string][2]uint64{"orders": {1, 1}}, growing)),
			base.Add(time.Duration(i)*10*time.Second), "")
	}
	now := base.Add(ticks * 10 * time.Second)

	s.mu.Lock()
	var kept, full int
	for k, se := range s.clusters["c1"].series {
		if k.Kind == KindStream || k.Kind == KindConsumer {
			kept++
			if len(se.pts) == ticks {
				full++
			}
		}
	}
	s.mu.Unlock()
	// One stream and five consumers against a cap of 4: four series are
	// kept, each with every tick.
	if kept != 4 || full != 4 {
		t.Fatalf("kept %d series, %d with all %d points; want 4 and 4", kept, full, ticks)
	}
	rep, _ := s.Report("c1", now)
	if len(rep.TopGrowth) != 3 {
		t.Errorf("top growth = %d consumers, want the 3 that have a series", len(rep.TopGrowth))
	}
	if rep.Coverage.EvictedSeries == 0 {
		t.Error("refused series must show in coverage")
	}
}
