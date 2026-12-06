package notify

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/1995parham/cheshmhayash/internal/metrics"
)

const (
	// queueSize is how many notifications wait for one provider. An
	// advisory storm (a cluster-wide leader election) fills it in a
	// moment; what does not fit is dropped and counted, so NATS never
	// waits on a webhook and memory stays bounded.
	queueSize = 256
	// sendTimeout bounds one webhook call.
	sendTimeout = 10 * time.Second
	// dropLogInterval is the least time between two "queue full" logs of
	// one provider, so a storm writes one line per interval, not one per
	// advisory.
	dropLogInterval = 30 * time.Second
)

// worker sends one provider's notifications in order, one at a time, from
// a bounded queue.
type worker struct {
	p       Provider
	queue   chan Notification
	log     *slog.Logger
	metrics *metrics.Metrics

	// dropped counts drops since the last drop log; lastDropLog is the
	// time of that log in Unix nanoseconds.
	dropped     atomic.Uint64
	lastDropLog atomic.Int64
}

func newWorker(p Provider, size int, log *slog.Logger, m *metrics.Metrics) *worker {
	return &worker{p: p, queue: make(chan Notification, size), log: log, metrics: m}
}

// offer queues n without blocking. When the queue is full, n is dropped
// and counted. The caller holds the manager's lock, so the queue is open.
func (w *worker) offer(n Notification) {
	select {
	case w.queue <- n:
	default:
		w.drop()
	}
}

func (w *worker) drop() {
	w.metrics.NotifyDropped(w.p.Name())
	w.dropped.Add(1)
	now := time.Now().UnixNano()
	last := w.lastDropLog.Load()
	if now-last < int64(dropLogInterval) || !w.lastDropLog.CompareAndSwap(last, now) {
		return
	}
	w.log.Warn("notify queue full, notifications dropped",
		"provider", w.p.Name(),
		"dropped", w.dropped.Swap(0),
		"queue_size", cap(w.queue),
	)
}

// run sends until the queue is closed and empty. Once ctx ends, each send
// fails at once, so the rest of the queue drains quickly.
func (w *worker) run(ctx context.Context) {
	for n := range w.queue {
		w.send(ctx, n)
	}
}

func (w *worker) send(ctx context.Context, n Notification) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if err := w.p.Send(ctx, n); err != nil {
		w.metrics.NotifyFailed(w.p.Name())
		if !errors.Is(err, context.Canceled) {
			w.log.Warn("notify send failed",
				"cluster", n.Cluster,
				"provider", w.p.Name(),
				"err", err,
			)
		}
		return
	}
	w.metrics.NotifySent(w.p.Name())
}
