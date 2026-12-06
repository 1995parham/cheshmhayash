package consumer

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/nats-io/nats.go"
	"github.com/urfave/cli/v3"

	"github.com/1995parham/cheshmhayash/internal/ops/cleanup"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/config"
	"github.com/1995parham/cheshmhayash/internal/ops/infra/natsctx"
	"github.com/1995parham/cheshmhayash/internal/ops/manifest"
	"github.com/1995parham/cheshmhayash/internal/ops/protect"
)

func applyCommand() *cli.Command {
	return &cli.Command{
		Name:  "apply",
		Usage: "apply a cleanup manifest, re-verifying each consumer before deletion",
		UsageText: "cheshmhayash consumer apply <manifest.yaml|-> [--dry-run]\n\n" +
			"Reads the manifest produced by `cheshmhayash consumer scan --emit-manifest`,\n" +
			"re-queries each consumer's current state, and deletes those that are\n" +
			"still stale. Consumers that have been active since the manifest was\n" +
			"generated are preserved without modification.\n\n" +
			"Pass `-` as the path to read the manifest from stdin (for piping a\n" +
			"manifest straight from a chat bot or another process).",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "re-verify and log decisions, but don't delete anything",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() != 1 {
				return errors.New("usage: cheshmhayash consumer apply <manifest.yaml|->")
			}

			path := cmd.Args().First()

			var (
				m   *manifest.Manifest
				err error
			)

			if path == "-" {
				m, err = manifest.ReadFrom(cmd.Reader)
			} else {
				m, err = manifest.Read(path)
			}

			if err != nil {
				return err
			}

			guard, err := protectorFrom(cmd.Root().String("ops-config"))
			if err != nil {
				return err
			}

			result, err := cleanup.Apply(ctx, m, cleanup.Options{
				Connect:   cliConnector(ctx),
				APIPrefix: natsctx.APIPrefix,
				DryRun:    cmd.Bool("dry-run"),
				Protect:   guard,
			})
			for _, ev := range result.Events {
				logEvent(ev)
			}

			fmt.Fprintf(os.Stderr, "\nsummary: %s\n", result.Summary())

			return err
		},
	}
}

// protectorFrom loads the protect rules from config. Deletion paths build
// this even when the operator configured nothing, so the default metadata
// key is honoured out of the box.
func protectorFrom(configPath string) (*protect.Protector, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}

	return protect.New(cfg.Protect)
}

// cliConnector returns the cleanup.Connector for the CLI: it dials each
// cluster through its natscli context, bounded by ctx.
func cliConnector(ctx context.Context) cleanup.Connector {
	return func(cluster string) (*nats.Conn, func(), error) {
		nc, err := natsctx.Connect(ctx, cluster)
		if err != nil {
			return nil, nil, fmt.Errorf("connect %s: %w", cluster, err)
		}

		return nc.Conn, nc.Close, nil
	}
}

func logEvent(ev cleanup.Event) {
	tag := fmt.Sprintf("%s | %s/%s", ev.Cluster, ev.Stream, ev.Consumer)
	if ev.Detail != "" {
		fmt.Fprintf(os.Stderr, "%-7s %s (%s)\n", ev.Action, tag, ev.Detail)
	} else {
		fmt.Fprintf(os.Stderr, "%-7s %s\n", ev.Action, tag)
	}
}
