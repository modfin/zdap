// Command zdap-controller is the central config, queue and trigger service for
// a fleet of zdapd instances. This first slice only monitors: it polls each
// instance's developer API and mTLS job list and shows them in a web UI.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modfin/zdap/internal/controller"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/controller/web"
	"github.com/urfave/cli/v2"
)

func main() {
	app := &cli.App{
		Name:  "zdap-controller",
		Usage: "manage a fleet of zdapd instances",
		Commands: []*cli.Command{
			{
				Name:   "serve",
				Usage:  "poll the instances and serve the web UI (configured by CONTROLLER_* env vars)",
				Action: serve,
			},
		},
	}
	if err := app.Run(os.Args); err != nil {
		fmt.Fprintln(os.Stderr, "zdap-controller:", err)
		os.Exit(1)
	}
}

func serve(c *cli.Context) error {
	cfg, err := controller.LoadConfig()
	if err != nil {
		return err
	}
	tlsCfg, err := cfg.ClientTLS()
	if err != nil {
		return err
	}
	verifier, err := cfg.Verifier()
	if err != nil {
		return err
	}
	if verifier == nil {
		slog.Warn("CONTROLLER_AUTH=off: ANYONE WHO CAN REACH " + cfg.Listen + " CAN USE THE CONTROLLER. For local development only.")
	}
	if tlsCfg == nil {
		slog.Warn("no controller certificate (CONTROLLER_TLS_*): jobs on zdapd's mTLS server will not be shown")
	}

	ctx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DB)
	if err != nil {
		return err
	}
	defer st.Close()

	fl := fleet.New(st, cfg.PollInterval, cfg.ConfigInterval, cfg.User, tlsCfg)
	ui, err := web.New(st, fl, verifier)
	if err != nil {
		return err
	}

	go fl.Run(ctx)
	go prune(ctx, st, cfg.LogRetentionDays, cfg.JobRetentionDays)
	return ui.Serve(ctx, cfg.Listen)
}

// prune removes old job logs and jobs once a day, starting a minute after
// startup so that a restart loop does not prune on every start.
func prune(ctx context.Context, st *store.Store, logDays, jobDays int) {
	if logDays == 0 && jobDays == 0 {
		slog.Info("job retention is off: logs and jobs are kept for good")
		return
	}
	cutoff := func(days int, now time.Time) time.Time {
		if days == 0 {
			return time.Time{}
		}
		return now.AddDate(0, 0, -days)
	}
	wait := time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = 24 * time.Hour
		now := time.Now()
		p, err := st.PruneJobs(ctx, cutoff(logDays, now), cutoff(jobDays, now))
		if err != nil {
			slog.Error("pruning job history", "err", err)
			continue
		}
		if p.Logs > 0 || p.Jobs > 0 {
			slog.Info("pruned job history", "logs", p.Logs, "log_lines", p.LogLines, "jobs", p.Jobs,
				"log_retention_days", logDays, "job_retention_days", jobDays)
		}
	}
}
