package consumer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/1995parham/cheshmhayash/internal/ops/cleanup"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/config"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/natsctx"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
	"github.com/1995parham/cheshmhayash/internal/ops/scanner"
	"github.com/1995parham/cheshmhayash/internal/version"
)

func scanCommand() *cli.Command {
	return &cli.Command{
		Name:  "scan",
		Usage: "enumerate and classify consumers in one cluster, optionally checking a peer",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:     "context",
				Usage:    "NATS context name to scan",
				Required: true,
			},
			&cli.StringFlag{
				Name:  "peer-context",
				Usage: "sibling cluster context for cross-region peer checks (overrides config)",
			},
			&cli.StringFlag{
				Name:  "stream",
				Usage: "only scan this stream (default: all streams)",
			},
			&cli.StringFlag{
				Name:  "format",
				Usage: "output format: tsv | json | pretty",
			},
			&cli.IntFlag{
				Name:  "min-pending",
				Usage: "only report consumers with num_pending above this value",
			},
			&cli.DurationFlag{
				Name:  "min-idle",
				Usage: "only report consumers idle longer than this",
			},
			&cli.StringFlag{
				Name:  "emit-manifest",
				Usage: "also write a YAML cleanup manifest of stale rows to this path (for use with `consumer apply`)",
			},
			&cli.BoolFlag{
				Name:  "force",
				Usage: "overwrite an existing manifest at --emit-manifest path",
			},
			&cli.BoolFlag{
				Name: "delete",
				Usage: "delete the stale consumers this scan found, without the manifest round-trip. " +
					"Each one is re-verified immediately before deletion and skipped if it became " +
					"active or is externally managed. Combine with --dry-run to preview",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "with --delete, report what would be deleted without deleting it",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			cfg, err := config.Load(cmd.Root().String("ops-config"))
			if err != nil {
				return err
			}

			guard, err := protect.New(cfg.Protect)
			if err != nil {
				return err
			}

			opts := scanner.Options{
				Stream:     cmd.String("stream"),
				MinPending: cfg.Defaults.MinPending,
				MinIdle:    cfg.Defaults.MinIdle,
				Protect:    guard,
			}
			if cmd.IsSet("min-pending") {
				opts.MinPending = int64(cmd.Int("min-pending"))
			}

			if cmd.IsSet("min-idle") {
				opts.MinIdle = cmd.Duration("min-idle")
			}

			ctxName := cmd.String("context")

			peerName := cmd.String("peer-context")
			if peerName == "" {
				if c, ok := cfg.Contexts[ctxName]; ok {
					peerName = c.Peer
				}
			}

			format := cmd.String("format")
			if format == "" {
				format = cfg.Defaults.Format
			}

			if format == "" {
				format = "tsv"
			}

			scanCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()

			nc, err := natsctx.Connect(ctx, ctxName)
			if err != nil {
				return fmt.Errorf("connect %s: %w", ctxName, err)
			}
			defer nc.Close()

			var peer *natsctx.Conn
			if peerName != "" {
				peer, err = natsctx.Connect(ctx, peerName)
				if err != nil {
					return fmt.Errorf("connect peer %s: %w", peerName, err)
				}
				defer peer.Close()
			}

			rows, err := scanner.Scan(scanCtx, nc, peer, opts)
			if err != nil {
				return err
			}

			if manifestPath := cmd.String("emit-manifest"); manifestPath != "" {
				m := buildManifest(rows, ctxName, peerName, opts)
				if err := m.Write(manifestPath, cmd.Bool("force")); err != nil {
					return err
				}

				fmt.Fprintf(os.Stderr, "wrote manifest %s (%d stale entries)\n", manifestPath, len(m.Entries))
			}

			if cmd.Bool("delete") {
				if err := deleteStale(ctx, rows, ctxName, peerName, opts, guard, cmd.Bool("dry-run")); err != nil {
					return err
				}
			}

			switch format {
			case "json":
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")

				return enc.Encode(rows)
			case "tsv":
				w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
				if _, err := fmt.Fprintln(w, "stream\tconsumer\tstatus\tpending\tidle\tpeer_status\trenamed_to\tmanaged"); err != nil {
					return err
				}

				for _, r := range rows {
					if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n",
						r.Stream, r.Consumer, r.Status, r.NumPending, r.Idle.Truncate(time.Second),
						r.PeerStatus, r.RenamedTo, r.Managed); err != nil {
						return err
					}
				}

				return w.Flush()
			case "pretty":
				renderPretty(os.Stdout, rows)

				return nil
			default:
				return fmt.Errorf("unknown --format %q (want tsv|json|pretty)", format)
			}
		},
	}
}

// deleteStale runs the stale rows straight through cleanup.Apply, skipping
// the manifest round-trip. This is `scan --delete`: the human is at the
// keyboard, so the approval gate buys nothing, but every other safety
// property still holds — re-verification against live state and the
// external-ownership veto both run inside Apply, immediately before each
// delete.
func deleteStale(
	ctx context.Context, rows []scanner.Row, ctxName, peerName string,
	opts scanner.Options, guard *protect.Protector, dryRun bool,
) error {
	m := buildManifest(rows, ctxName, peerName, opts)
	if len(m.Entries) == 0 {
		fmt.Fprintln(os.Stderr, "nothing to delete")

		return nil
	}

	result, err := cleanup.Apply(ctx, m, cleanup.Options{
		Connect:   cliConnector(ctx),
		APIPrefix: natsctx.APIPrefix,
		DryRun:    dryRun,
		Protect:   guard,
	})
	for _, ev := range result.Events {
		logEvent(ev)
	}

	fmt.Fprintf(os.Stderr, "\nsummary: %s\n", result.Summary())

	return err
}

func buildManifest(rows []scanner.Row, ctxName, peerName string, opts scanner.Options) *manifest.Manifest {
	m := &manifest.Manifest{
		Version:     manifest.Version,
		GeneratedAt: time.Now().UTC(),
		GeneratedBy: "cheshmhayash " + version.String(),
		Scan: manifest.ScanInfo{
			Context:     ctxName,
			PeerContext: peerName,
			Stream:      opts.Stream,
			MinPending:  opts.MinPending,
			MinIdle:     opts.MinIdle,
		},
	}

	for _, r := range rows {
		if r.Status != scanner.StatusStale {
			continue
		}

		// Something else owns this consumer's lifecycle. Keeping it out of the
		// manifest means it is never even proposed for deletion; cleanup.Apply
		// would refuse it anyway, but an operator should not have to read a
		// deletion proposal that can never be honoured.
		if r.Managed != "" {
			continue
		}

		entry := manifest.Entry{
			Cluster:    r.Cluster,
			Stream:     r.Stream,
			Consumer:   r.Consumer,
			Status:     string(r.Status),
			PeerStatus: string(r.PeerStatus),
			NumPending: r.NumPending,
			Idle:       r.Idle.Truncate(time.Second),
			LastAck:    r.LastAck.UTC(),
		}

		// A detected rename explains the staleness — record it so the operator
		// reviewing the manifest knows this is a superseded old name, not a
		// silently abandoned consumer.
		if r.RenamedTo != "" {
			entry.Reason = fmt.Sprintf("likely renamed to %s (same filter subject)", r.RenamedTo)
		}

		m.Entries = append(m.Entries, entry)
	}

	return m
}
