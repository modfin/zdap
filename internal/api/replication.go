package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/modfin/zdap/internal/config"
	"github.com/modfin/zdap/internal/core"
	"github.com/modfin/zdap/internal/fileset"
	"github.com/modfin/zdap/internal/jobs"
	"github.com/modfin/zdap/internal/replication"
	"github.com/modfin/zdap/internal/zfs"
)

// StartReplication serves the node-to-node API on its own mTLS listener.
//
// It is deliberately not folded into the developer API: that one is
// unauthenticated and every developer and CI job reaches it, so requiring
// client certificates there would mean issuing a certificate to each of them.
// Keeping the two apart also lets the replication port be firewalled on its own.
func StartReplication(ctx context.Context, cfg *config.Config, app *core.Core, z *zfs.ZFS, m *config.TLSMaterial) error {
	e := echo.New()

	// A panic in a handler here would otherwise take the whole daemon down with
	// it, stopping restores and clone serving on this node because a peer sent
	// something malformed.
	e.Use(middleware.Recover())

	// A received base is only used once the pool runs, so tell it, as a build
	// on this node does.
	recv := replication.NewReceiver(z.Pool(), servesResource(app), func(resource string) {
		app.TriggerClonePool(resource)
	})
	client := replication.NewClient(m, cfg.ReplicationPort, app.ReplicationPeers)
	reg := app.Jobs()

	// Each push is a job here too, so that a node taking in a base does not
	// look idle. Run, not Start: the receive lives as long as the request.
	e.POST("/replication/bases/:dataset", func(c *echo.Context) error {
		dataset, from := c.Param("dataset"), sender(c.Request())
		resource, _ := replication.ParseBaseName(dataset)
		err := reg.Run(c.Request().Context(), jobs.Receive, resource, jobs.ByPeer, func(ctx context.Context) error {
			t := jobs.FromContext(ctx)
			t.SetDataset(dataset)
			t.Stage("receive")
			t.Note("receiving %s from %s", dataset, from)
			return recv.Recv(ctx, dataset, from, c.Request().Body, t)
		})
		return replicationError(c, err, nil)
	})

	e.GET("/replication/bases/:dataset/resume", func(c *echo.Context) error {
		token, err := recv.ResumeToken(c.Request().Context(), c.Param("dataset"))
		return replicationError(c, err, map[string]string{"token": token})
	})

	// Build a base here. Asynchronous because a restore runs for hours; the
	// caller polls the job. Today only the local CLI uses this, but a central
	// scheduler would drive exactly the same endpoint.
	e.POST("/replication/resources/:resource/build", func(c *echo.Context) error {
		resource := c.Param("resource")
		if !app.HasResource(resource) {
			return c.JSON(http.StatusNotFound, map[string]string{"error": "no such resource"})
		}
		id := reg.Start(jobs.Build, resource, jobs.ByAPI, func(ctx context.Context) error {
			return app.CreateBaseAndSnap(ctx, resource, false)
		})
		return c.JSON(http.StatusAccepted, map[string]string{"job": id})
	})

	// Clone pools only run in the daemon, so a base made by another zdapd
	// command, such as `zdapd create snap`, is not used until the pool's next
	// hourly pass. That command calls this to have the pool run now. It is
	// here rather than on the developer API because only a node should be
	// able to ask.
	e.POST("/replication/resources/:resource/clone-pool/refresh", func(c *echo.Context) error {
		resource := c.Param("resource")
		if !app.HasResource(resource) {
			return c.JSON(http.StatusNotFound, map[string]string{"error": "no such resource"})
		}
		if !app.TriggerClonePool(resource) {
			return c.NoContent(http.StatusNoContent) // the resource has no pool
		}
		return c.NoContent(http.StatusAccepted)
	})

	// Push an already-built base to explicit targets. The targets come from the
	// request rather than only from replicate_to so that a scheduler can steer
	// replication without rewriting config files on every host.
	e.POST("/replication/resources/:resource/replicate", func(c *echo.Context) error {
		resource := c.Param("resource")
		var body struct {
			Targets []string `json:"targets"`
			Dataset string   `json:"dataset"`
		}
		if err := c.Bind(&body); err != nil {
			return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		r, ok := app.GetResource(resource)
		if !ok {
			return c.JSON(http.StatusNotFound, map[string]string{"error": "no such resource"})
		}

		// The name sent is the pool's, not the request's: the request only
		// selects among this resource's finished bases.
		dataset, err := chooseBase(c.Request().Context(), z, resource, body.Dataset)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errNoBase) {
				status = http.StatusNotFound
			}
			return c.JSON(status, map[string]string{"error": err.Error()})
		}

		// A scheduler may choose which peers, but only among the configured
		// ones. The client enforces this again on every push; checking here
		// as well turns a bad target into a 400 rather than a failed job.
		targets := body.Targets
		if len(targets) == 0 {
			targets = r.ReplicateTo
		}
		for _, t := range targets {
			if _, err := client.ResolvePeer(t); err != nil {
				return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			}
		}

		id := reg.Start(jobs.Replicate, resource, jobs.ByAPI, func(ctx context.Context) error {
			job := jobs.FromContext(ctx)
			job.SetDataset(dataset)
			job.Stage("send")
			job.Note("Replicating %s to %v", dataset, targets)
			return replication.PushAll(ctx, client, z.Pool(), dataset, targets, job.Report)
		})
		return c.JSON(http.StatusAccepted, map[string]string{"job": id, "dataset": dataset})
	})

	// Every job this node runs is listed, including the builds its own cron
	// starts, so a controller can see what the node is busy with and when it
	// is idle.
	//
	// Listing exists so a restarted caller can find work it no longer has ids
	// for. Without it a scheduler that lost its state could not tell a transfer
	// still running from one that never started, and would try again -- the
	// in-flight guard would refuse the duplicate, but as an error rather than
	// as "already in progress".
	e.GET("/replication/jobs", func(c *echo.Context) error {
		return c.JSON(http.StatusOK, reg.List(c.QueryParam("state")))
	})

	e.GET("/replication/jobs/:id", func(c *echo.Context) error {
		j, ok := reg.Get(c.Param("id"))
		if !ok {
			return c.JSON(http.StatusNotFound, map[string]string{"error": "no such job"})
		}
		return c.JSON(http.StatusOK, j)
	})

	// The node's resource configuration as it is on disk: each
	// *.resource.yml with the files it references. Read per request rather
	// than taken from what is loaded, so that a controller sees a file that
	// does not parse -- zdapd keeps running on the last set that did -- and
	// a script edited since the last reload. Only a node and the controller
	// can ask: the files include the resources' docker env.
	e.GET("/replication/config", func(c *echo.Context) error {
		sets, err := fileset.Read(app.ConfigDir())
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return c.JSON(http.StatusOK, map[string]any{"sets": sets})
	})

	// The output of a job's scripts and zdapd's own notes on it, line by
	// line. ?after=<seq> returns only the lines after one already fetched, so
	// a caller following a running job does not fetch the whole log each time.
	e.GET("/replication/jobs/:id/log", func(c *echo.Context) error {
		after := 0
		if a := c.QueryParam("after"); a != "" {
			n, err := strconv.Atoi(a)
			if err != nil || n < 0 {
				return c.JSON(http.StatusBadRequest, map[string]string{"error": "after must be a line number"})
			}
			after = n
		}
		l, ok := reg.Log(c.Param("id"), after)
		if !ok {
			return c.JSON(http.StatusNotFound, map[string]string{"error": "no such job"})
		}
		return c.JSON(http.StatusOK, l)
	})

	addr := fmt.Sprintf(":%d", cfg.ReplicationPort)
	ln, err := tls.Listen("tcp", addr, m.ServerTLS())
	if err != nil {
		return fmt.Errorf("could not listen for replication on %s: %w", addr, err)
	}
	// No read or write timeouts: a base is streamed in a single request that can
	// run for hours. The client's context bounds it instead.
	srv := &http.Server{Handler: e}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	fmt.Println("== Starting Replication Server ==", addr)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func servesResource(app *core.Core) func(string) bool {
	return func(resource string) bool { return app.HasResource(resource) }
}

// sender names the node pushing a base: the name in its certificate, which the
// fleet CA vouches for, and the address it connected from.
func sender(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		if cn := r.TLS.PeerCertificates[0].Subject.CommonName; cn != "" {
			return cn + " (" + host + ")"
		}
	}
	return host
}

func replicationError(c *echo.Context, err error, ok any) error {
	var rejected *replication.Rejected
	switch {
	case err == nil:
		if ok == nil {
			return c.NoContent(http.StatusOK)
		}
		return c.JSON(http.StatusOK, ok)
	case errors.As(err, &rejected):
		return c.JSON(http.StatusForbidden, map[string]string{"error": rejected.Reason})
	default:
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

// errNoBase is a request for a base that is not there to send.
var errNoBase = errors.New("no such base")

// chooseBase picks the base to push for a resource: the one requested, or the
// newest when none is. Either way it has to be a base of exactly that resource
// and one that finished, which is to say one that has its @snap.
//
// Matching the resource as a name prefix would let "postgres-shop" pick up
// postgres-shop-v2's bases. And a base left by a failed restore has no
// snapshot but may have the newest timestamp, so picking by name alone would
// push a base that cannot be sent.
func chooseBase(ctx context.Context, z *zfs.ZFS, resource, requested string) (string, error) {
	lst, err := z.Load(ctx)
	if err != nil {
		return "", err
	}
	var snaps []string
	for _, s := range lst.Snaps() {
		snaps = append(snaps, s.Name)
	}
	return pickBase(lst.Bases(), snaps, resource, requested)
}

// pickBase is chooseBase without the pool, so the choice can be tested.
func pickBase(bases, snaps []string, resource, requested string) (string, error) {
	finished := map[string]bool{}
	for _, s := range snaps {
		finished[strings.TrimSuffix(s, "@snap")] = true
	}

	var found []string
	for _, b := range bases {
		if res, ok := replication.ParseBaseName(b); !ok || res != resource || !finished[b] {
			continue
		}
		if requested != "" && b == requested {
			return b, nil
		}
		found = append(found, b)
	}
	if requested != "" {
		return "", fmt.Errorf("%w: %q is not a finished base of resource %q", errNoBase, requested, resource)
	}
	if len(found) == 0 {
		return "", fmt.Errorf("%w: no finished bases for resource %q", errNoBase, resource)
	}
	sort.Strings(found)
	return found[len(found)-1], nil
}
