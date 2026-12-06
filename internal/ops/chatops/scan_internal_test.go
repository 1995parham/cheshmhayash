package chatops

import (
	"context"
	neturl "net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
)

func TestFormatScanReplySignsTheStoredManifest(t *testing.T) {
	st, err := store.NewFile(t.TempDir())
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	ctx := context.Background()
	m := &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: time.Now(),
		Entries:     []manifest.Entry{{Cluster: "c", Stream: "s", Consumer: "x"}},
	}

	if err := st.Put(ctx, "chat-a-1", m); err != nil {
		t.Fatalf("Put: %v", err)
	}

	signer := approval.NewSigner("key", time.Hour)
	reply := formatScanReply(ctx, Deps{Store: st, BaseURL: "https://bot.example.com", Signer: signer}, "a", "chat-a-1", m, 1)

	link := regexp.MustCompile(`https://bot\.example\.com/approve/\S+`).FindString(reply)
	if link == "" {
		t.Fatalf("reply has no approve link:\n%s", reply)
	}

	u, err := neturl.Parse(link)
	if err != nil {
		t.Fatalf("parse %s: %v", link, err)
	}

	stored, _ := st.Get(ctx, "chat-a-1")
	if err := signer.Verify(approval.Approve, "chat-a-1", stored, u.Query().Get("token")); err != nil {
		t.Fatalf("token in reply does not verify: %v", err)
	}

	if !strings.Contains(reply, "single use") {
		t.Errorf("reply should say the link works once:\n%s", reply)
	}
}

func TestFormatScanReplyWithoutSigner(t *testing.T) {
	m := &manifest.Manifest{Version: manifest.Version, Entries: []manifest.Entry{{Stream: "s", Consumer: "x"}}}

	reply := formatScanReply(context.Background(), Deps{BaseURL: "https://bot.example.com"}, "a", "id", m, 1)
	if strings.Contains(reply, "/approve/") || !strings.Contains(reply, "approve URL not generated") {
		t.Fatalf("reply without a signer must not carry a link:\n%s", reply)
	}
}
