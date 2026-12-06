package cleanup

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/nats.go"

	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

// waitFor polls cond until it holds or two seconds pass. Server-side state
// such as push_bound and num_waiting follows client actions asynchronously.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for %s", what)
}

func actionOf(t *testing.T, r *Result, consumer string) Event {
	t.Helper()

	for _, ev := range r.Events {
		if ev.Consumer == consumer {
			return ev
		}
	}

	t.Fatalf("no event for consumer %q in %+v", consumer, r.Events)

	return Event{}
}

// Re-verification against a live server: every consumer is named in the
// manifest, but only the one nothing touches is deleted. A push consumer
// with a bound subscriber, a pull consumer with a waiting pull request and a
// consumer that acked after the manifest was written are kept. The deleted
// consumer's name starts with a dash, which the nats CLI reads as a flag,
// so this also proves the raw-subject delete path.
func TestApplyKeepsLiveConsumersAndDeletesLeadingDashName(t *testing.T) {
	nc, connect := startJetStream(t)

	mgr, err := jsm.New(nc)
	if err != nil {
		t.Fatalf("jsm.New: %v", err)
	}

	if _, err := mgr.NewStream("rides", jsm.Subjects("rides.>"), jsm.MemoryStorage()); err != nil {
		t.Fatalf("create stream: %v", err)
	}

	// The manifest predates everything the consumers do below.
	generatedAt := time.Now().UTC().Add(-time.Minute)

	// Push consumer with a live subscriber on its deliver subject.
	pushed, err := mgr.NewConsumer("rides", jsm.DurableName("pushed"), jsm.DeliverySubject("deliver.pushed"), jsm.AcknowledgeExplicit())
	if err != nil {
		t.Fatalf("create push consumer: %v", err)
	}

	sub, err := nc.SubscribeSync("deliver.pushed")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	t.Cleanup(func() { _ = sub.Unsubscribe() })

	waitFor(t, "push_bound", func() bool {
		st, err := pushed.State()

		return err == nil && st.PushBound
	})

	// Pull consumer with a pull request waiting for a message. Its filter
	// keeps the message published below for "acked" from satisfying the
	// pull.
	waiter, err := mgr.NewConsumer("rides", jsm.DurableName("waiter"), jsm.FilterStreamBySubject("rides.waiter"), jsm.AcknowledgeExplicit())
	if err != nil {
		t.Fatalf("create waiter: %v", err)
	}

	inbox := nats.NewInbox()

	pull, err := nc.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe inbox: %v", err)
	}

	t.Cleanup(func() { _ = pull.Unsubscribe() })

	next := fmt.Sprintf(`{"batch":1,"expires":%d}`, time.Minute.Nanoseconds())
	if err := nc.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.rides.waiter", inbox, []byte(next)); err != nil {
		t.Fatalf("pull request: %v", err)
	}

	waitFor(t, "num_waiting", func() bool {
		st, err := waiter.State()

		return err == nil && st.NumWaiting > 0
	})

	// Pull consumer that acks a message after the manifest was written.
	acked, err := mgr.NewConsumer("rides", jsm.DurableName("acked"), jsm.FilterStreamBySubject("rides.acked"), jsm.AcknowledgeExplicit())
	if err != nil {
		t.Fatalf("create acked consumer: %v", err)
	}

	if _, err := nc.Request("rides.acked", []byte("hi"), 2*time.Second); err != nil {
		t.Fatalf("publish: %v", err)
	}

	msg, err := nc.Request("$JS.API.CONSUMER.MSG.NEXT.rides."+acked.Name(), []byte("1"), 2*time.Second)
	if err != nil {
		t.Fatalf("next msg: %v", err)
	}

	if err := msg.AckSync(); err != nil {
		t.Fatalf("ack: %v", err)
	}

	// The consumer nothing touches, with a name the nats CLI cannot delete.
	mkConsumer(t, mgr, "rides", "-orphan", nil)

	m := &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: generatedAt,
		Entries: []manifest.Entry{
			{Cluster: "test", Stream: "rides", Consumer: "pushed"},
			{Cluster: "test", Stream: "rides", Consumer: "waiter"},
			{Cluster: "test", Stream: "rides", Consumer: "acked"},
			{Cluster: "test", Stream: "rides", Consumer: "-orphan"},
		},
	}

	result, err := Apply(t.Context(), m, Options{Connect: connect})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if result.Preserved != 3 || result.Deleted != 1 || result.Failed != 0 {
		t.Fatalf("want 3 preserved / 1 deleted / 0 failed, got %s: %+v", result.Summary(), result.Events)
	}

	wantDetail := map[string]string{
		"pushed": "push_bound=true",
		"waiter": "num_waiting=1",
	}

	for consumer, detail := range wantDetail {
		if ev := actionOf(t, result, consumer); ev.Action != ActionActive || ev.Detail != detail {
			t.Errorf("%s: got %s %q, want %s %q", consumer, ev.Action, ev.Detail, ActionActive, detail)
		}
	}

	if ev := actionOf(t, result, "acked"); ev.Action != ActionActive {
		t.Errorf("acked: got %s %q, want %s", ev.Action, ev.Detail, ActionActive)
	}

	if ev := actionOf(t, result, "-orphan"); ev.Action != ActionDeleted {
		t.Errorf("-orphan: got %s %q, want %s", ev.Action, ev.Detail, ActionDeleted)
	}

	for _, name := range []string{"pushed", "waiter", "acked"} {
		if !exists(t, mgr, "rides", name) {
			t.Errorf("live consumer %s was deleted", name)
		}
	}

	if exists(t, mgr, "rides", "-orphan") {
		t.Error("-orphan survived apply")
	}

	// A second run finds it gone rather than failing.
	again, err := Apply(t.Context(), &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: generatedAt,
		Entries:     []manifest.Entry{{Cluster: "test", Stream: "rides", Consumer: "-orphan"}},
	}, Options{Connect: connect})
	if err != nil {
		t.Fatalf("second Apply: %v", err)
	}

	if again.Gone != 1 {
		t.Errorf("second run: want 1 gone, got %s", again.Summary())
	}
}

// The JetStream API prefix comes from Options.APIPrefix; when resolving it
// fails, every entry of that cluster is a connection failure and nothing is
// asked of the server.
func TestApplyAPIPrefixError(t *testing.T) {
	nc, connect := startJetStream(t)

	mgr, err := jsm.New(nc)
	if err != nil {
		t.Fatalf("jsm.New: %v", err)
	}

	if _, err := mgr.NewStream("rides", jsm.Subjects("rides.>"), jsm.MemoryStorage()); err != nil {
		t.Fatalf("create stream: %v", err)
	}

	mkConsumer(t, mgr, "rides", "orphan", nil)

	m := &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: time.Now().UTC(),
		Entries:     []manifest.Entry{{Cluster: "test", Stream: "rides", Consumer: "orphan"}},
	}

	result, err := Apply(t.Context(), m, Options{
		Connect:   connect,
		APIPrefix: func(string) (string, error) { return "", errors.New("no such context") },
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if ev := actionOf(t, result, "orphan"); ev.Action != ActionConnFail {
		t.Errorf("got %s %q, want %s", ev.Action, ev.Detail, ActionConnFail)
	}

	if !exists(t, mgr, "rides", "orphan") {
		t.Error("consumer deleted although its cluster's API prefix could not be resolved")
	}

	// The default prefix, given explicitly, deletes it.
	result, err = Apply(t.Context(), m, Options{
		Connect:   connect,
		APIPrefix: func(string) (string, error) { return DefaultAPIPrefix, nil },
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if result.Deleted != 1 {
		t.Errorf("want 1 deleted with the default prefix, got %s", result.Summary())
	}
}

// A cancelled context stops the requests: the entry fails instead of being
// deleted, and the consumer survives. Apply itself returns early on a
// cancelled context, so the test calls applyOnCluster, which issues the
// requests.
func TestApplyOnClusterHonoursCancelledContext(t *testing.T) {
	nc, _ := startJetStream(t)

	mgr, err := jsm.New(nc)
	if err != nil {
		t.Fatalf("jsm.New: %v", err)
	}

	if _, err := mgr.NewStream("rides", jsm.Subjects("rides.>"), jsm.MemoryStorage()); err != nil {
		t.Fatalf("create stream: %v", err)
	}

	mkConsumer(t, mgr, "rides", "orphan", nil)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	r := &Result{}
	entries := []manifest.Entry{{Cluster: "test", Stream: "rides", Consumer: "orphan"}}
	applyOnCluster(ctx, nc, DefaultAPIPrefix, "test", entries, time.Now(), Options{}, r)

	if r.Failed != 1 {
		t.Errorf("want 1 failed with a cancelled ctx, got %s: %+v", r.Summary(), r.Events)
	}

	if !exists(t, mgr, "rides", "orphan") {
		t.Error("consumer deleted with a cancelled context")
	}
}
