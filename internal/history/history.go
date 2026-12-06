package history

import (
	"sort"
	"time"
)

// MinGrowthSpan is the minimum observation span a consumer needs before
// its backlog trend is ranked — shorter spans are noise, not growth.
const MinGrowthSpan = 30 * time.Second

// MinGrowthPoints is the minimum number of samples a consumer trend
// needs before it is ranked.
const MinGrowthPoints = 3

// MinGrowthPerMin is the smallest backlog rate that counts as growth.
// Slopes below it are rounding noise around a flat backlog.
const MinGrowthPerMin = 1e-6

// Series is the wire shape of one two-value time series: each point is
// [unix_ms, v1, v2] and Resets holds the timestamps where the resource
// was recreated (trends must not span these boundaries).
type Series struct {
	Labels [2]string   `json:"labels"`
	Points [][]float64 `json:"points"`
	Resets []int64     `json:"resets,omitempty"`
}

// Coverage describes how complete the recorded history is, so the UI can
// say "15m window, but only 4m observed" instead of drawing false data.
type Coverage struct {
	From              *time.Time `json:"from,omitempty"`
	To                *time.Time `json:"to,omitempty"`
	Samples           int        `json:"samples"`
	SamplesExpected   int        `json:"samples_expected"`
	PartialSamples    int        `json:"partial_samples"`
	ErrorSamples      int        `json:"error_samples"`
	Gaps              int        `json:"gaps"`
	LargestGapSeconds float64    `json:"largest_gap_seconds"`
	EvictedSeries     int        `json:"evicted_series"`
	Complete          bool       `json:"complete"`
	Notes             []string   `json:"notes,omitempty"`
}

// Growth is one consumer's backlog trend over its observed span.
// Backlog is num_pending + num_ack_pending: work not yet done, whether
// undelivered or delivered-but-unacked. Rates come from a least-squares
// slope over the latest incarnation's samples (resets restart it). The
// pending and ack-pending rates keep their sign, so a falling pending
// shows next to a rising ack-pending; BacklogPerMin is their sum, and
// only a total of at least MinGrowthPerMin counts as growth.
type Growth struct {
	Account          string  `json:"account"`
	Stream           string  `json:"stream"`
	Consumer         string  `json:"consumer"`
	BacklogPerMin    float64 `json:"backlog_per_min"`
	PendingPerMin    float64 `json:"pending_per_min"`
	AckPendingPerMin float64 `json:"ack_pending_per_min"`
	Pending          uint64  `json:"pending"`
	AckPending       uint64  `json:"ack_pending"`
	ObservedSeconds  float64 `json:"observed_seconds"`
	Points           int     `json:"points"`
	Reset            bool    `json:"reset"`
}

// Report is the /history response: coverage, folded cluster totals and
// the top consumers by backlog growth.
type Report struct {
	Cluster             string    `json:"cluster"`
	Generated           time.Time `json:"generated"`
	WindowSeconds       int       `json:"window_seconds"`
	SamplePeriodSeconds int       `json:"sample_period_seconds"`
	Coverage            Coverage  `json:"coverage"`
	Storage             *Series   `json:"storage,omitempty"` // [messages, bytes] totals
	Assets              *Series   `json:"assets,omitempty"`  // [streams, consumers] counts
	TopGrowth           []Growth  `json:"top_pending_growth"`
}

// StreamHistory is the /history/streams/{s} response.
type StreamHistory struct {
	Account  string   `json:"account"`
	Stream   string   `json:"stream"`
	Coverage Coverage `json:"coverage"`
	Storage  *Series  `json:"storage"` // [messages, bytes]
}

// ConsumerHistory is the /history/consumers/{c} response.
type ConsumerHistory struct {
	Account  string   `json:"account"`
	Stream   string   `json:"stream"`
	Consumer string   `json:"consumer"`
	Coverage Coverage `json:"coverage"`
	Backlog  *Series  `json:"backlog"` // [num_pending, num_ack_pending]
	Growth   *Growth  `json:"growth"`
}

// TrafficAvailability states whether NATS-level traffic rates and active
// connection counts can be charted from the overview snapshots. They
// cannot: the JSZ reply carries only JetStream data (verified against
// nats-server, see TestJSMOverviewShape), and fetching VARZ/CONNZ for
// them would add monitoring requests, which this feature never does.
type TrafficAvailability struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// TrafficUnavailableReason is the documented limitation, rendered by the
// UI next to the server activity charts.
const TrafficUnavailableReason = "NATS traffic rates and active connections are not part of the " +
	"$SYS.REQ.SERVER.PING.JSZ overview snapshot; charting them would require extra VARZ/CONNZ " +
	"monitoring requests, which this feature does not make. Shown instead: JetStream API " +
	"request rates derived from the same snapshot."

// ServerHistory is one entry of /history/servers.
type ServerHistory struct {
	Server    string              `json:"server"`
	APIRate   *Series             `json:"api_rate"`   // [req_per_sec, err_per_sec]
	APITotals *Series             `json:"api_totals"` // cumulative [total, errors]
	Traffic   TrafficAvailability `json:"traffic"`
}

// ServersReport is the /history/servers response.
type ServersReport struct {
	Cluster   string          `json:"cluster"`
	Coverage  Coverage        `json:"coverage"`
	Servers   []ServerHistory `json:"servers"`
	Generated time.Time       `json:"generated"`
}

// Coverage returns the window-completeness report for a cluster.
func (s *Store) Coverage(cluster string) Coverage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.coverageLocked(cluster, time.Now())
}

func (s *Store) coverageLocked(cluster string, now time.Time) Coverage {
	ch := s.clusters[cluster]
	if ch == nil {
		return Coverage{
			SamplesExpected: s.expectedSamples(),
			Notes:           []string{"no samples recorded yet"},
		}
	}

	cov := Coverage{
		SamplesExpected: s.expectedSamples(),
		EvictedSeries:   ch.evicted,
		Complete:        true,
	}

	windowStart := now.Add(-s.opts.Window)
	var prev time.Time
	for _, tk := range ch.ticks {
		if tk.err {
			cov.ErrorSamples++
			continue
		}
		if cov.From == nil {
			t := tk.t
			cov.From = &t
		}
		t := tk.t
		cov.To = &t
		cov.Samples++
		if tk.partial {
			cov.PartialSamples++
		}
		if !prev.IsZero() {
			if gap := tk.t.Sub(prev); gap > 2*s.opts.SamplePeriod+s.opts.SamplePeriod/2 {
				cov.Gaps++
				if sec := gap.Seconds(); sec > cov.LargestGapSeconds {
					cov.LargestGapSeconds = sec
				}
			}
		}
		prev = tk.t
	}

	if cov.From != nil && cov.From.After(windowStart.Add(s.opts.SamplePeriod)) {
		cov.Notes = append(cov.Notes, "window not yet fully observed")
		cov.Complete = false
	}
	if cov.ErrorSamples > 0 {
		cov.Notes = append(cov.Notes, "some refreshes failed")
		cov.Complete = false
	}
	if cov.PartialSamples > 0 {
		cov.Notes = append(cov.Notes, "some refreshes missed servers")
		cov.Complete = false
	}
	if cov.Gaps > 0 {
		cov.Notes = append(cov.Notes, "samples missing inside the window")
		cov.Complete = false
	}
	if cov.EvictedSeries > 0 {
		cov.Notes = append(cov.Notes, "series evicted by memory caps")
		cov.Complete = false
	}
	return cov
}

func (s *Store) expectedSamples() int {
	return int(s.opts.Window / s.opts.SamplePeriod)
}

// Report builds the top-growth view for the cluster as of now.
func (s *Store) Report(cluster string, now time.Time) (Report, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	ch := s.clusters[cluster]
	rep := Report{
		Cluster:             cluster,
		Generated:           now,
		WindowSeconds:       int(s.opts.Window.Seconds()),
		SamplePeriodSeconds: int(s.opts.SamplePeriod.Seconds()),
		Coverage:            s.coverageLocked(cluster, now),
		TopGrowth:           []Growth{},
	}
	if ch == nil {
		return rep, false
	}

	cutoff := now.Add(-s.opts.Window).UnixMilli()
	for k, se := range ch.series {
		switch k.Kind {
		case KindTotals:
			sr := s.seriesLocked(se, cutoff)
			if k.Name == "" {
				rep.Storage = sr
			} else {
				sr.Labels = [2]string{"streams", "consumers"}
				rep.Assets = sr
			}
		case KindConsumer:
			g := growthOf(se, cutoff)
			// "Fastest growing" ranks positive backlog growth only.
			if g != nil && g.BacklogPerMin > 0 {
				rep.TopGrowth = append(rep.TopGrowth, *g)
			}
		case KindStream, KindServer:
			// Reported by the detail endpoints, not the summary.
		}
	}

	sort.Slice(rep.TopGrowth, func(i, j int) bool {
		if rep.TopGrowth[i].BacklogPerMin != rep.TopGrowth[j].BacklogPerMin {
			return rep.TopGrowth[i].BacklogPerMin > rep.TopGrowth[j].BacklogPerMin
		}
		return rep.TopGrowth[i].Account+rep.TopGrowth[i].Stream+rep.TopGrowth[i].Consumer <
			rep.TopGrowth[j].Account+rep.TopGrowth[j].Stream+rep.TopGrowth[j].Consumer
	})
	if len(rep.TopGrowth) > 5 {
		rep.TopGrowth = rep.TopGrowth[:5]
	}
	return rep, true
}

// ConsumerSeries returns one consumer's backlog history.
func (s *Store) ConsumerSeries(cluster, account, stream, consumer string, now time.Time) (ConsumerHistory, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	ch := s.clusters[cluster]
	out := ConsumerHistory{
		Account:  account,
		Stream:   stream,
		Consumer: consumer,
		Coverage: s.coverageLocked(cluster, now),
		Growth:   &Growth{},
	}
	if ch == nil {
		return out, false
	}
	se := ch.series[Key{Kind: KindConsumer, Account: account, Stream: stream, Name: consumer}]
	if se == nil {
		return out, false
	}
	cutoff := now.Add(-s.opts.Window).UnixMilli()
	out.Backlog = s.seriesLocked(se, cutoff)
	if g := growthOf(se, cutoff); g != nil {
		out.Growth = g
	}
	return out, true
}

// StreamSeries returns one stream's storage history.
func (s *Store) StreamSeries(cluster, account, stream string, now time.Time) (StreamHistory, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	ch := s.clusters[cluster]
	out := StreamHistory{Account: account, Stream: stream, Coverage: s.coverageLocked(cluster, now)}
	if ch == nil {
		return out, false
	}
	se := ch.series[Key{Kind: KindStream, Account: account, Stream: stream}]
	if se == nil {
		return out, false
	}
	out.Storage = s.seriesLocked(se, now.Add(-s.opts.Window).UnixMilli())
	return out, true
}

// AllServers returns per-server API activity series for the cluster.
func (s *Store) AllServers(cluster string, now time.Time) (ServersReport, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	ch := s.clusters[cluster]
	rep := ServersReport{
		Cluster:   cluster,
		Coverage:  s.coverageLocked(cluster, now),
		Servers:   []ServerHistory{},
		Generated: now,
	}
	if ch == nil {
		return rep, false
	}
	cutoff := now.Add(-s.opts.Window).UnixMilli()
	for k, se := range ch.series {
		if k.Kind != KindServer {
			continue
		}
		totals := s.seriesLocked(se, cutoff)
		rep.Servers = append(rep.Servers, ServerHistory{
			Server:    k.Name,
			APIRate:   rateOf(totals),
			APITotals: totals,
			Traffic:   TrafficAvailability{Available: false, Reason: TrafficUnavailableReason},
		})
	}
	sort.Slice(rep.Servers, func(i, j int) bool { return rep.Servers[i].Server < rep.Servers[j].Server })
	return rep, true
}

// seriesLocked renders one series to the wire shape, dropping points
// older than cutoff.
func (s *Store) seriesLocked(se *series, cutoff int64) *Series {
	out := &Series{Labels: labelsOf(se.key.Kind), Resets: append([]int64(nil), se.resets...)}
	for _, p := range se.pts {
		if p.t < cutoff {
			continue
		}
		out.Points = append(out.Points, []float64{float64(p.t), p.v[0], p.v[1]})
	}
	if out.Points == nil {
		out.Points = [][]float64{}
	}
	return out
}

func labelsOf(k Kind) [2]string {
	switch k {
	case KindStream:
		return [2]string{"messages", "bytes"}
	case KindConsumer:
		return [2]string{"num_pending", "num_ack_pending"}
	case KindServer:
		return [2]string{"api_total", "api_errors"}
	case KindTotals:
		return [2]string{"messages", "bytes"}
	}
	return [2]string{"", ""}
}

// growthOf fits the backlog slope of a consumer's latest incarnation
// (samples after the last reset). Returns nil when the observation is
// too short to call it growth.
func growthOf(se *series, cutoff int64) *Growth {
	// Latest incarnation: drop samples before the last reset.
	pts := se.pts
	if len(se.resets) > 0 {
		last := se.resets[len(se.resets)-1]
		i := sort.Search(len(pts), func(i int) bool { return pts[i].t >= last })
		pts = pts[i:]
	}
	i := 0
	for i < len(pts) && pts[i].t < cutoff {
		i++
	}
	pts = pts[i:]

	if len(pts) < MinGrowthPoints {
		return nil
	}
	span := time.Duration(pts[len(pts)-1].t-pts[0].t) * time.Millisecond
	if span < MinGrowthSpan {
		return nil
	}

	pendingSlope := slope(pts, 0)
	ackSlope := slope(pts, 1)
	// The least-squares slope is linear, so the backlog's slope is the sum
	// of the two. Judge growth on that sum: a pending that falls faster
	// than ack-pending rises is a shrinking backlog. A flat backlog can
	// come out of the fit as ~1e-15 from rounding; that is not growth.
	backlog := pendingSlope + ackSlope
	if backlog < MinGrowthPerMin {
		backlog = 0
	}
	last := pts[len(pts)-1]

	return &Growth{
		Account:          se.key.Account,
		Stream:           se.key.Stream,
		Consumer:         se.key.Name,
		BacklogPerMin:    backlog,
		PendingPerMin:    pendingSlope,
		AckPendingPerMin: ackSlope,
		Pending:          uint64(last.v[0]),
		AckPending:       uint64(last.v[1]),
		ObservedSeconds:  span.Seconds(),
		Points:           len(pts),
		Reset:            len(se.resets) > 0,
	}
}

// slope is the least-squares slope of value column col per minute.
func slope(pts []point, col int) float64 {
	n := float64(len(pts))
	if n < 2 {
		return 0
	}
	t0 := pts[0].t
	var sumX, sumY, sumXY, sumXX float64
	for _, p := range pts {
		x := float64(p.t-t0) / 60000 // minutes
		y := p.v[col]
		sumX += x
		sumY += y
		sumXY += x * y
		sumXX += x * x
	}
	den := n*sumXX - sumX*sumX
	if den == 0 {
		return 0
	}
	return (n*sumXY - sumX*sumY) / den
}

// rateOf turns a cumulative counter series into a per-second rate series.
// Pairs that span a counter reset (value decreased) yield no rate point.
func rateOf(totals *Series) *Series {
	out := &Series{Labels: [2]string{"req_per_sec", "err_per_sec"}, Points: [][]float64{}}
	for i := 1; i < len(totals.Points); i++ {
		prev, cur := totals.Points[i-1], totals.Points[i]
		dt := (cur[0] - prev[0]) / 1000 // seconds
		if dt <= 0 {
			continue
		}
		if cur[1] < prev[1] || cur[2] < prev[2] {
			continue // counter reset — rate across it is meaningless
		}
		out.Points = append(out.Points, []float64{cur[0], (cur[1] - prev[1]) / dt, (cur[2] - prev[2]) / dt})
	}
	return out
}
