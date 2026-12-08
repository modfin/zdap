// Command zdap-controller is the central config, queue and trigger service for
// a fleet of zdapd instances. This first slice only monitors: it polls each
// instance's developer API and mTLS job list and shows them in a web UI.
package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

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
	return ui.Serve(ctx, cfg.Listen)
}
