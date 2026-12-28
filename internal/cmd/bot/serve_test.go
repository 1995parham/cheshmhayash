package bot

import (
	"strings"
	"testing"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/config"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
	"github.com/1995parham/cheshmhayash/internal/ops/scanner"
)

func validBot(kind string) config.Bot {
	return config.Bot{
		Schedules: []config.Schedule{{Name: "s", Cron: "@daily", Context: "prod-a", Kind: kind}},
		Store:     "file:///tmp/cheshmhayash",
		Notify:    []string{"stdout://"},
	}
}

func TestValidateBotConfigAcceptsScheduleKinds(t *testing.T) {
	kinds := []string{
		"", // empty defaults to consumer-stale
		config.KindConsumerStale,
		config.KindStreamUnlimited,
		config.KindPeerCheck,
		config.KindStreamReport,
	}

	for _, k := range kinds {
		b := validBot(k)
		if err := validateBotConfig(&b); err != nil {
			t.Errorf("kind %q rejected: %v", k, err)
		}
	}
}

func TestValidateBotConfigRejectsUnknownKind(t *testing.T) {
	b := validBot("bogus")
	if err := validateBotConfig(&b); err == nil {
		t.Error("unknown schedule kind accepted")
	}
}

func TestBuildMessageLinks(t *testing.T) {
	s := config.Schedule{Name: "daily"}
	m := &manifest.Manifest{Entries: []manifest.Entry{{Stream: "s", Consumer: "x"}}}

	msg := buildMessage(s, m, "daily-1", approval.Links{
		Approve: "https://bot.example.com/approve/daily-1?token=a",
		View:    "https://bot.example.com/manifest/daily-1?token=v",
	})
	if !strings.Contains(msg.Body, "https://bot.example.com/approve/daily-1?token=a") {
		t.Errorf("body missing approve link:\n%s", msg.Body)
	}

	if msg.Link != "https://bot.example.com/manifest/daily-1?token=v" {
		t.Errorf("Link=%q want the signed viewer URL", msg.Link)
	}

	bare := buildMessage(s, m, "daily-1", approval.Links{})
	if strings.Contains(bare.Body, "Approve") || bare.Link != "" {
		t.Errorf("without signed links the message must carry none: body=%q link=%q", bare.Body, bare.Link)
	}
}

func TestBuildPeerCheckMessage(t *testing.T) {
	s := config.Schedule{Name: "nightly", Context: "prod-a"}
	ghosts := []scanner.PeerRow{
		{Peer: "n3", Health: scanner.PeerGhost, Offline: 2, Groups: 2, Sample: []string{"rides"}},
	}

	msg := buildPeerCheckMessage(s, ghosts)

	if !strings.Contains(msg.Title, "ghost peers") {
		t.Errorf("title = %q", msg.Title)
	}

	for _, want := range []string{"1 ghost peer", "n3", "prod-a"} {
		if !strings.Contains(msg.Body, want) {
			t.Errorf("body missing %q:\n%s", want, msg.Body)
		}
	}

	// Notify-only: no manifest to approve.
	if msg.ManifestID != "" {
		t.Errorf("manifest id = %q, want empty (notify-only)", msg.ManifestID)
	}
}

func TestBuildStreamReportMessage(t *testing.T) {
	s := config.Schedule{Name: "nightly", Context: "prod-a"}
	under := []scanner.StreamReportRow{{Stream: "rides", Replicas: 1, Messages: 42}}
	skew := []scanner.ServerLoad{{Server: "n1", Leads: 5, Replicas: 9}}

	msg := buildStreamReportMessage(s, under, skew)

	for _, want := range []string{"under-replicated", "rides", "R=1", "Placement skew", "n1"} {
		if !strings.Contains(msg.Body, want) {
			t.Errorf("body missing %q:\n%s", want, msg.Body)
		}
	}

	if msg.ManifestID != "" {
		t.Errorf("manifest id = %q, want empty (notify-only)", msg.ManifestID)
	}
}

func TestSkipUnsafePeers(t *testing.T) {
	m := &manifest.Manifest{Entries: []manifest.Entry{
		{Consumer: "gone", PeerStatus: string(scanner.StatusAbsent)},
		{Consumer: "failed-over", PeerStatus: string(scanner.StatusActive)},
		{Consumer: "peer-unreadable", PeerStatus: string(scanner.StatusError)},
		{Consumer: "dead-both", PeerStatus: string(scanner.StatusStale)},
		{Consumer: "no-peer"},
	}}

	skipUnsafePeers(m)

	for _, e := range m.Entries {
		want := e.Consumer == "failed-over" || e.Consumer == "peer-unreadable"
		if e.Skip != want {
			t.Errorf("%s: skip = %v, want %v", e.Consumer, e.Skip, want)
		}
	}
}
