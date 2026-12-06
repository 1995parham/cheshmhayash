package history

import (
	"container/list"
	"log/slog"
	"sync"
	"time"
)

// Options bounds the memory the store may use and sizes the window.
type Options struct {
	// Window is how far back the history reaches (15 minutes by default).
	Window time.Duration
	// SamplePeriod is the overview refresh period; it turns the window
	// into an expected-sample count for the coverage report.
	SamplePeriod time.Duration
	// MaxSamplesPerSeries hard-caps the points kept for one series even
	// if the window would hold more (fast refresh periods).
	MaxSamplesPerSeries int
	// MaxSeriesPerCluster caps the stream and consumer series tracked per
	// cluster; the least recently seen are evicted first, so resource
	// churn cannot grow the store without bound. The per-server and
	// totals series do not count.
	MaxSeriesPerCluster int
	// MaxSeriesTotal caps stream and consumer series across all clusters
	// (same exemption as MaxSeriesPerCluster).
	MaxSeriesTotal int
}

// DefaultOptions matches a default deployment (10s refresh, 15m window).
func DefaultOptions() Options {
	return Options{
		Window:              15 * time.Minute,
		SamplePeriod:        10 * time.Second,
		MaxSamplesPerSeries: 720,
		MaxSeriesPerCluster: 1500,
		MaxSeriesTotal:      6000,
	}
}

func (o Options) withDefaults() Options {
	d := DefaultOptions()
	if o.Window <= 0 {
		o.Window = d.Window
	}
	if o.SamplePeriod <= 0 {
		o.SamplePeriod = d.SamplePeriod
	}
	if o.MaxSamplesPerSeries <= 0 {
		o.MaxSamplesPerSeries = d.MaxSamplesPerSeries
	}
	if o.MaxSeriesPerCluster <= 0 {
		o.MaxSeriesPerCluster = d.MaxSeriesPerCluster
	}
	if o.MaxSeriesTotal <= 0 {
		o.MaxSeriesTotal = d.MaxSeriesTotal
	}
	return o
}

// Kind identifies what a series tracks.
type Kind string

// The kinds of series the store tracks.
const (
	KindStream   Kind = "stream"
	KindConsumer Kind = "consumer"
	KindServer   Kind = "server"
	KindTotals   Kind = "totals"
)

// Key is the identity of one logical resource: the configured cluster
// plus account/stream/consumer (or the server name, for per-server
// series).
type Key struct {
	Kind    Kind   `json:"kind"`
	Account string `json:"account,omitempty"`
	Stream  string `json:"stream,omitempty"`
	Name    string `json:"name,omitempty"`
}

// point is one sample: t in unix milliseconds and up to two values whose
// meaning depends on the series kind:
//
//	stream:   [messages, bytes]
//	consumer: [num_pending, num_ack_pending]
//	server:   [js api total, js api errors] (cumulative counters)
//	totals:   [messages, bytes]
type point struct {
	t int64
	v [2]float64
}

type series struct {
	key     Key
	owner   *clusterHist
	created string // resource created timestamp; a change = new incarnation
	pts     []point
	resets  []int64 // unix ms boundaries where the resource was recreated
	elem    *list.Element
}

type tickMeta struct {
	t       time.Time
	err     bool
	partial bool
}

type clusterHist struct {
	name        string
	series      map[Key]*series
	ticks       []tickMeta // trimmed to the window
	prevReplies int        // replies in the previous successful tick
	resources   int        // stream + consumer series: what the caps bound
	evicted     int        // stream + consumer series dropped by the caps
	lastEvictMS int64      // when evicted was last increased (unix ms)
}

// Store keeps the bounded history for every configured cluster.
type Store struct {
	opts Options
	log  *slog.Logger

	mu       sync.Mutex
	clusters map[string]*clusterHist
	lru      list.List // *series, front = most recently seen
	total    int       // stream + consumer series across all clusters
}

// New builds a store. Record is safe to call from the overview refresher
// and Query from HTTP handlers concurrently.
func New(opts Options, log *slog.Logger) *Store {
	if log == nil {
		log = slog.Default()
	}
	return &Store{
		opts:     opts.withDefaults(),
		log:      log,
		clusters: make(map[string]*clusterHist),
	}
}

// Record folds one refresh tick into the history. updated is the tick's
// timestamp (the snapshot time, not call time); errMsg non-empty records
// a failed refresh as a coverage gap without samples. Parse work happens
// before the lock so queries never wait on decoding.
func (s *Store) Record(cluster string, data []byte, updated time.Time, errMsg string) {
	var f frame
	var err error
	if errMsg == "" {
		f, err = fold(data)
		if err != nil {
			errMsg = err.Error()
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	ch := s.clusters[cluster]
	if ch == nil {
		ch = &clusterHist{name: cluster, series: make(map[Key]*series)}
		s.clusters[cluster] = ch
	}

	if errMsg != "" {
		s.log.Warn("history: refresh failed, coverage gap", "cluster", cluster, "err", errMsg)
		ch.ticks = append(ch.ticks, tickMeta{t: updated, err: true})
		s.trim(ch, updated)
		return
	}

	// A tick is partial when fewer servers answered than on the previous
	// tick (a server is down or slow). Comparing with the previous tick
	// instead of an all-time peak lets the flag clear by itself once the
	// cluster settles at a new size.
	partial := f.replies < ch.prevReplies
	ch.prevReplies = f.replies
	if f.replies == 0 {
		partial = true // no server answered — nothing to sample
	}
	ch.ticks = append(ch.ticks, tickMeta{t: updated, partial: partial})

	// A resource missing from a complete tick was deleted (or its whole
	// account/stream went away): drop its series so it stops being ranked
	// as a growing backlog and reported as current. On a partial tick
	// nothing is dropped — the replies that carry it may just be missing.
	if !partial {
		s.dropAbsent(ch, &f)
	}

	ms := updated.UnixMilli()

	// Per-server series: cumulative JS API counters.
	for _, srv := range f.servers {
		s.append(ch, Key{Kind: KindServer, Name: srv.name}, "", ms,
			[2]float64{float64(srv.apiTotal), float64(srv.apiErrors)})
	}

	// Totals count every logical resource once (folded), so replicas do
	// not multiply the sum.
	s.append(ch, Key{Kind: KindTotals}, "", ms,
		[2]float64{float64(f.totals.messages), float64(f.totals.bytes)})
	s.append(ch, Key{Kind: KindTotals, Name: "assets"}, "", ms,
		[2]float64{float64(f.totals.streams), float64(f.totals.consumers)})

	for _, st := range f.streams {
		s.append(ch, Key{Kind: KindStream, Account: st.account, Stream: st.stream},
			st.created, ms, [2]float64{float64(st.msgs), float64(st.bytes)})
	}
	for _, c := range f.consumers {
		s.append(ch, Key{Kind: KindConsumer, Account: c.account, Stream: c.stream, Name: c.consumer},
			c.created, ms, [2]float64{float64(c.pending), float64(c.ackPending)})
	}

	s.trim(ch, updated)
}

// append adds one point, detecting resource recreation via a changed
// created timestamp and capping the per-series ring.
func (s *Store) append(ch *clusterHist, key Key, created string, ms int64, v [2]float64) {
	se := ch.series[key]
	if se == nil {
		se = &series{key: key, owner: ch, created: created}
		se.elem = s.lru.PushFront(se)
		ch.series[key] = se
		s.track(se)
		s.evict(ms)
	} else {
		if created != "" && se.created != "" && created != se.created {
			// New incarnation (resource recreated under the same name):
			// mark the boundary so trends don't span it.
			se.resets = append(se.resets, ms)
			se.pts = se.pts[:0]
		}
		se.created = created
		s.lru.MoveToFront(se.elem)
	}

	se.pts = append(se.pts, point{t: ms, v: v})
	if len(se.pts) > s.opts.MaxSamplesPerSeries {
		se.pts = se.pts[len(se.pts)-s.opts.MaxSamplesPerSeries:]
	}
}

// pinned reports whether a series is exempt from the caps. The per-server
// and totals series are few (one per server, two per cluster) and carry
// the cluster-wide trends, so they must survive even when a cluster has
// more streams and consumers than MaxSeriesPerCluster; only stream and
// consumer series count against the caps.
func pinned(k Kind) bool { return k == KindServer || k == KindTotals }

// track counts a newly created series against the caps.
func (s *Store) track(se *series) {
	if !pinned(se.key.Kind) {
		se.owner.resources++
		s.total++
	}
}

// evict enforces the per-cluster and global caps by dropping the least
// recently seen stream or consumer series (pinned series are skipped).
// Evictions are counted and surface in Coverage so the UI can represent
// the degraded history honestly.
func (s *Store) evict(ms int64) {
	drop := func(e *list.Element) {
		se := e.Value.(*series)
		se.owner.evicted++
		se.owner.lastEvictMS = ms
		s.removeSeries(se)
	}
	// leastRecent returns the oldest evictable series, restricted to one
	// cluster when ch is non-nil.
	leastRecent := func(ch *clusterHist) *list.Element {
		for e := s.lru.Back(); e != nil; e = e.Prev() {
			se := e.Value.(*series)
			if pinned(se.key.Kind) || (ch != nil && se.owner != ch) {
				continue
			}
			return e
		}
		return nil
	}
	for s.total > s.opts.MaxSeriesTotal {
		e := leastRecent(nil)
		if e == nil {
			return
		}
		drop(e)
	}
	for _, ch := range s.clusters {
		for ch.resources > s.opts.MaxSeriesPerCluster {
			e := leastRecent(ch)
			if e == nil {
				break
			}
			drop(e)
		}
	}
}

// trim drops samples (and then empty series) older than the window.
func (s *Store) trim(ch *clusterHist, now time.Time) {
	cutoff := now.Add(-s.opts.Window).UnixMilli()

	first := 0
	for first < len(ch.ticks) && ch.ticks[first].t.UnixMilli() < cutoff {
		first++
	}
	if first > 0 {
		ch.ticks = append(ch.ticks[:0], ch.ticks[first:]...)
	}

	// Evictions age out with the window: once nothing has been evicted
	// for a whole window the history is complete again.
	if ch.evicted > 0 && cutoff > ch.lastEvictMS {
		ch.evicted = 0
	}

	for _, se := range ch.series {
		i := 0
		for i < len(se.pts) && se.pts[i].t < cutoff {
			i++
		}
		if i > 0 {
			se.pts = append(se.pts[:0], se.pts[i:]...)
		}
		// Keep resets inside the window only.
		j := 0
		for j < len(se.resets) && se.resets[j] < cutoff {
			j++
		}
		if j > 0 {
			se.resets = append(se.resets[:0], se.resets[j:]...)
		}
		if len(se.pts) == 0 && len(se.resets) == 0 {
			s.removeSeries(se)
		}
	}
}

// removeSeries takes a series out of its cluster, the LRU and the cap
// counts. It is the single way a series leaves the store.
func (s *Store) removeSeries(se *series) {
	if se.elem != nil {
		s.lru.Remove(se.elem)
		se.elem = nil
		if !pinned(se.key.Kind) {
			se.owner.resources--
			s.total--
		}
	}
	delete(se.owner.series, se.key)
}

// dropAbsent removes every stream and consumer series that f does not
// carry. Per-server and totals series are never dropped here (a server
// that stops answering is a partial tick, and the totals are per tick).
func (s *Store) dropAbsent(ch *clusterHist, f *frame) {
	present := make(map[Key]struct{}, len(f.streams)+len(f.consumers))
	for i := range f.streams {
		st := &f.streams[i]
		present[Key{Kind: KindStream, Account: st.account, Stream: st.stream}] = struct{}{}
	}
	for i := range f.consumers {
		c := &f.consumers[i]
		present[Key{Kind: KindConsumer, Account: c.account, Stream: c.stream, Name: c.consumer}] = struct{}{}
	}
	for _, se := range ch.series {
		if pinned(se.key.Kind) {
			continue
		}
		if _, ok := present[se.key]; !ok {
			s.removeSeries(se)
		}
	}
}
