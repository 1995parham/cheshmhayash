// Package chatops is the chat-frontend-agnostic command dispatcher.
//
// Both transports — the legacy /slash HTTP handler and the pull-mode
// WebSocket listener that cheshmhayash uses against Mattermost servers without
// outbound slash-command support — feed text through Dispatch and render
// the returned reply verbatim. Anything that wants to add a new sink
// (Slack RTM, Matrix, an IRC bridge) only needs to plug into Dispatch.
package chatops

import (
	"context"
	"fmt"
	"strconv"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
	"github.com/1995parham/cheshmhayash/internal/ops/audit"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/store"
)

// Deps is the set of dependencies the chat commands need. Both transports
// (HTTP /slash and the pull-mode WebSocket listener) build one of these
// and pass it to Dispatch.
//
// Store + Audit are always required. BaseURL + Signer are needed only by
// the on-demand scan command (which embeds a signed approve URL in its
// reply); other commands ignore them. A nil Signer means no signing_key is
// configured.
type Deps struct {
	Store   store.Store
	Audit   *audit.Logger
	BaseURL string
	Signer  *approval.Signer
}

// Help is the canned usage message. It's identical across transports so
// users who hop between web slash commands and chat triggers learn one
// vocabulary.
func Help(trigger string) string {
	if trigger == "" {
		trigger = "/cheshmhayash"
	}

	return "cheshmhayash commands:\n" +
		fmt.Sprintf("- `%s list` — list stored manifest IDs\n", trigger) +
		fmt.Sprintf("- `%s show <id>` — preview a manifest\n", trigger) +
		fmt.Sprintf("- `%s clusters` — list NATS contexts this bot can dial\n", trigger) +
		fmt.Sprintf("- `%s streams [ctx]` — list streams (one ctx or all)\n", trigger) +
		fmt.Sprintf("- `%s stream <ctx> <name>` — single-stream detail\n", trigger) +
		fmt.Sprintf("- `%s last <ctx> <stream> [<subject>]` — metadata for the last message\n", trigger) +
		fmt.Sprintf("- `%s consumers <ctx> <stream>` — all consumers, unfiltered\n", trigger) +
		fmt.Sprintf("- `%s usage [ctx]` — aggregate footprint + top streams by bytes\n", trigger) +
		fmt.Sprintf("- `%s cluster <ctx>` — connected server, peers, account\n", trigger) +
		fmt.Sprintf("- `%s scan <ctx> [<stream>]` — on-demand scan, replies with approve URL\n", trigger) +
		fmt.Sprintf("- `%s help` — this message", trigger)
}

const (
	listLimit  = 20
	showLimit  = 10
	timeLayout = "2006-01-02T15:04:05Z"
)

// Dispatch parses the user's argv and returns the reply text to render.
// trigger is purely cosmetic — used to echo the right prefix in help.
func Dispatch(ctx context.Context, deps Deps, trigger string, argv []string) string {
	if len(argv) == 0 {
		return Help(trigger)
	}

	switch argv[0] {
	case "list":
		return list(ctx, deps.Store)
	case "show":
		if len(argv) < 2 {
			return fmt.Sprintf("usage: `%s show <manifest-id>`", trigger)
		}

		return show(ctx, deps.Store, argv[1])
	case "clusters":
		return clusters(ctx)
	case "streams":
		target := ""
		if len(argv) >= 2 {
			target = argv[1]
		}

		return streams(ctx, target)
	case "stream":
		if len(argv) < 3 {
			return fmt.Sprintf("usage: `%s stream <ctx> <name>`", trigger)
		}

		return streamDetail(ctx, argv[1], argv[2])
	case "last":
		if len(argv) < 3 {
			return fmt.Sprintf("usage: `%s last <ctx> <stream> [<subject>]`", trigger)
		}

		subjectArg := ""
		if len(argv) >= 4 {
			subjectArg = argv[3]
		}

		return streamLast(ctx, argv[1], argv[2], subjectArg)
	case "consumers":
		if len(argv) < 3 {
			return fmt.Sprintf("usage: `%s consumers <ctx> <stream>`", trigger)
		}

		return consumersDetail(ctx, argv[1], argv[2])
	case "usage":
		target := ""
		if len(argv) >= 2 {
			target = argv[1]
		}

		return usage(ctx, target)
	case "cluster":
		if len(argv) < 2 {
			return fmt.Sprintf("usage: `%s cluster <ctx>`", trigger)
		}

		return clusterDetail(ctx, argv[1])
	case "scan":
		if len(argv) < 2 {
			return fmt.Sprintf("usage: `%s scan <ctx> [<stream>]`", trigger)
		}

		streamArg := ""
		if len(argv) >= 3 {
			streamArg = argv[2]
		}

		return scan(ctx, deps, argv[1], streamArg)
	case "help":
		return Help(trigger)
	default:
		return fmt.Sprintf("unknown subcommand `%s`\n\n%s", argv[0], Help(trigger))
	}
}

func list(ctx context.Context, st store.Store) string {
	ids, err := st.List(ctx)
	if err != nil {
		return "list failed: " + err.Error()
	}

	if len(ids) == 0 {
		return "no manifests in store"
	}

	rows := make([][]string, 0, len(ids))

	for i, id := range ids {
		if i >= listLimit {
			rows = append(rows, []string{fmt.Sprintf("…and %d more", len(ids)-listLimit)})

			break
		}

		rows = append(rows, []string{"`" + id + "`"})
	}

	header := fmt.Sprintf("**Manifests in store** (%d)\n\n", len(ids))

	return header + mdTable([]string{"ID"}, rows)
}

func show(ctx context.Context, st store.Store, id string) string {
	m, err := st.Get(ctx, id)
	if err != nil {
		return fmt.Sprintf("manifest `%s` not found: %v", id, err)
	}

	rows := make([][]string, 0, len(m.Entries))

	for i, e := range m.Entries {
		if i >= showLimit {
			rows = append(rows, []string{fmt.Sprintf("…and %d more", len(m.Entries)-showLimit), "", "", ""})

			break
		}

		rows = append(rows, []string{
			"`" + e.Stream + "`",
			"`" + e.Consumer + "`",
			strconv.FormatInt(e.NumPending, 10),
			e.Idle.String(),
		})
	}

	header := fmt.Sprintf("**Manifest `%s`** — %d entries, generated %s\n\n",
		id, len(m.Entries), m.GeneratedAt.Format(timeLayout))

	return header + mdTable(
		[]string{"Stream", "Consumer", "Pending", "Idle"},
		rows,
	)
}
