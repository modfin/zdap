// Package web serves the controller's web UI: server-rendered pages, with
// htmx refreshing the live parts.
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/modfin/zdap/internal/controller/auth"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/jobs"
	"github.com/modfin/zdap/internal/replication"
)

//go:embed templates static
var assets embed.FS

// DefaultReplicationPort is zdapd's default REPLICATION_PORT.
const DefaultReplicationPort = 43220

// Server is the web UI.
type Server struct {
	store *store.Store
	fleet *fleet.Fleet
	// verifier checks epoxy's token on every request; nil when auth is off.
	verifier *auth.Verifier
	// pages render the partials. layouts are the same templates, never run:
	// a full page is rendered from a clone of one, given the request's user.
	pages, layouts map[string]*template.Template
}

// New parses the templates. verifier is nil to run without auth.
func New(st *store.Store, fl *fleet.Fleet, verifier *auth.Verifier) (*Server, error) {
	s := &Server{store: st, fleet: fl, verifier: verifier, pages: map[string]*template.Template{}, layouts: map[string]*template.Template{}}
	for _, p := range []string{"overview", "instance", "job", "resources", "resource", "version", "audit", "bases"} {
		for _, m := range []map[string]*template.Template{s.pages, s.layouts} {
			t, err := template.New(p).Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/parts.html", "templates/"+p+".html")
			if err != nil {
				return nil, fmt.Errorf("template %s: %w", p, err)
			}
			m[p] = t
		}
	}
	return s, nil
}

// Handler returns the routes.
func (s *Server) Handler() http.Handler {
	e := echo.New()
	// First, so that nothing, not even a static file, is served to a
	// request that has not shown who sent it.
	e.Use(s.authenticate)
	e.Use(sameOrigin)

	static, _ := fs.Sub(assets, "static")
	e.StaticFS("/static", static)

	e.GET("/", s.bases)
	e.GET("/instances", s.overview)
	e.GET("/partials/instances", s.overviewRows)
	e.POST("/instances", s.addInstance)
	e.GET("/instances/:id", s.instance)
	e.GET("/partials/instances/:id", s.instancePartial)
	e.POST("/instances/:id/delete", s.deleteInstance)
	e.GET("/resources", s.resources)
	e.GET("/resources/:name", s.resource)
	e.GET("/config/:id", s.configVersion)
	e.POST("/config/refresh", s.refreshConfig)
	e.GET("/audit", s.audit)
	e.GET("/instances/:id/jobs/:job", s.job)
	e.GET("/partials/instances/:id/jobs/:job", s.jobPartial)
	e.GET("/partials/instances/:id/jobs/:job/log", s.jobLog)
	return e
}

// Serve listens on addr until ctx is done.
func (s *Server) Serve(ctx context.Context, addr string) error {
	srv := &http.Server{Addr: addr, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	slog.Info("web UI listening", "addr", "http://"+addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// userKey is where authenticate leaves the user in the echo context.
const userKey = "user"

// AuthOff is who a change is recorded as made by when auth is off.
const AuthOff = "(auth off)"

// authenticate lets in only requests with a valid token from epoxy, and
// records who sent them.
func (s *Server) authenticate(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if s.verifier == nil {
			c.Set(userKey, AuthOff)
			return next(c)
		}
		r := c.Request()
		user, err := s.verifier.Verify(r.Header.Get(auth.Header))
		if err != nil {
			slog.Warn("request refused", "method", r.Method, "path", r.URL.Path, "remote", r.RemoteAddr, "err", err)
			return c.String(http.StatusUnauthorized, "not signed in: the controller is only reachable through epoxy")
		}
		c.Set(userKey, user)
		return next(c)
	}
}

// user is who sent the request, as authenticate found.
func user(c *echo.Context) string {
	u, _ := c.Get(userKey).(string)
	return u
}

// sameOrigin refuses state-changing requests from other sites. The UI has no
// login of its own, so without this any page a user visits could post a form
// to it.
func sameOrigin(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		r := c.Request()
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			return next(c)
		}
		origin := r.Header.Get("Origin")
		if origin == "" {
			return next(c)
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host {
			return c.String(http.StatusForbidden, "cross-site request refused")
		}
		return next(c)
	}
}

func (s *Server) render(c *echo.Context, code int, page, name string, data any) error {
	t := s.pages[page]
	if name == "layout" {
		// The header shows who is signed in. Partials do not, so only a
		// full page pays for the clone.
		var err error
		if t, err = s.layouts[page].Clone(); err != nil {
			slog.Error("render", "page", page, "err", err)
			return c.String(http.StatusInternalServerError, "could not render page")
		}
		u := user(c)
		t.Funcs(template.FuncMap{"user": func() string { return u }})
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		slog.Error("render", "page", page, "template", name, "err", err)
		return c.String(http.StatusInternalServerError, "could not render page")
	}
	return c.HTMLBlob(code, buf.Bytes())
}

type overviewData struct {
	Snaps []*fleet.Snapshot
	Form  addForm
	Now   time.Time
	// Due is each instance's most overdue base, by instance; nil for an
	// instance without bases.
	Due map[int64]*due
}

type addForm struct {
	Name            string
	APIAddr         string
	ReplicationPort string
	Error           string
}

func (s *Server) overviewData(c *echo.Context, f addForm) (overviewData, error) {
	if f.ReplicationPort == "" {
		f.ReplicationPort = strconv.Itoa(DefaultReplicationPort)
	}
	snaps, byRes, insts, err := s.loadConfig(c)
	if err != nil {
		return overviewData{Form: f}, err
	}
	now := time.Now()
	crons := schedulesOf(c.Request().Context(), snaps, byRes, insts)
	d := overviewData{Snaps: snaps, Form: f, Now: now, Due: map[int64]*due{}}
	for _, sn := range snaps {
		d.Due[sn.Instance.ID] = mostOverdue(sn, crons[sn.Instance.ID], now)
	}
	return d, nil
}

func (s *Server) overview(c *echo.Context) error {
	d, err := s.overviewData(c, addForm{})
	if err != nil {
		return err
	}
	return s.render(c, http.StatusOK, "overview", "layout", d)
}

func (s *Server) overviewRows(c *echo.Context) error {
	d, err := s.overviewData(c, addForm{})
	if err != nil {
		return err
	}
	return s.render(c, http.StatusOK, "overview", "rows", d)
}

func (s *Server) addInstance(c *echo.Context) error {
	f := addForm{
		Name:            strings.TrimSpace(c.FormValue("name")),
		APIAddr:         strings.TrimSpace(c.FormValue("api_addr")),
		ReplicationPort: strings.TrimSpace(c.FormValue("replication_port")),
	}
	port, err := validateInstance(f)
	if err == nil {
		_, err = s.store.AddInstance(c.Request().Context(), user(c), f.Name, f.APIAddr, port)
	}
	if err != nil {
		f.Error = err.Error()
		d, derr := s.overviewData(c, f)
		if derr != nil {
			return derr
		}
		return s.render(c, http.StatusBadRequest, "overview", "layout", d)
	}
	s.fleet.PollSoon()
	return c.Redirect(http.StatusSeeOther, "/instances")
}

func validateInstance(f addForm) (int, error) {
	if f.Name == "" || len(f.Name) > 64 {
		return 0, errors.New("name is required, at most 64 characters")
	}
	host, p, err := net.SplitHostPort(f.APIAddr)
	if err != nil || host == "" {
		return 0, fmt.Errorf("API address %q is not host:port", f.APIAddr)
	}
	if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("API port %q is not a port number", p)
	}
	port, err := strconv.Atoi(f.ReplicationPort)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("replication port %q is not a port number", f.ReplicationPort)
	}
	return port, nil
}

func (s *Server) snapshot(c *echo.Context) (*fleet.Snapshot, error) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		return nil, store.ErrNotFound
	}
	return s.fleet.Snapshot(c.Request().Context(), id)
}

// historyLimit is how many jobs the instance page lists.
const historyLimit = 50

// instanceView is an instance's page: its snapshot and its jobs.
type instanceView struct {
	*fleet.Snapshot
	History    []fleet.Job
	HistoryErr string
	// Dues places each resource's newest base against its schedule, by
	// resource.
	Dues map[string]*due
	// Rows are the resources table, by name; the page can re-sort them.
	Rows []fleet.Base
}

// resourceRows are the instance's resources by name, the page's default order.
func resourceRows(snap *fleet.Snapshot) []fleet.Base {
	rows := snap.Bases()
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Resource < rows[j].Resource })
	return rows
}

func (s *Server) instanceView(c *echo.Context) (instanceView, error) {
	snap, err := s.snapshot(c)
	if err != nil {
		return instanceView{}, err
	}
	v := instanceView{Snapshot: snap, Dues: map[string]*due{}, Rows: resourceRows(snap)}
	crons, err := s.schedules(c)
	if err != nil {
		return instanceView{}, err
	}
	now := time.Now()
	for _, d := range dues(snap, crons[snap.Instance.ID], now) {
		v.Dues[d.Resource] = d
	}
	if v.History, err = s.fleet.History(c.Request().Context(), snap, historyLimit); err != nil {
		v.HistoryErr = err.Error()
	}
	return v, nil
}

func (s *Server) instance(c *echo.Context) error {
	v, err := s.instanceView(c)
	if errors.Is(err, store.ErrNotFound) {
		return c.String(http.StatusNotFound, "no such instance")
	}
	if err != nil {
		return err
	}
	return s.render(c, http.StatusOK, "instance", "layout", v)
}

func (s *Server) instancePartial(c *echo.Context) error {
	v, err := s.instanceView(c)
	if errors.Is(err, store.ErrNotFound) {
		return c.String(http.StatusNotFound, "no such instance")
	}
	if err != nil {
		return err
	}
	return s.render(c, http.StatusOK, "instance", "live", v)
}

// jobView is a job's page.
type jobView struct {
	Instance store.Instance
	Job      fleet.Job
	// Live says the job came from the instance rather than the store.
	Live bool
	Log  jobs.Log
	// LogErr is why the log could not be read.
	LogErr string
	// LogPruned says retention has removed the log; the job is still kept.
	LogPruned bool
}

func (s *Server) jobView(c *echo.Context, withLog bool) (jobView, error) {
	snap, err := s.snapshot(c)
	if err != nil {
		return jobView{}, err
	}
	ctx := c.Request().Context()
	j, live, err := s.fleet.Job(ctx, snap, c.Param("job"))
	if err != nil {
		return jobView{}, err
	}
	v := jobView{Instance: snap.Instance, Job: j, Live: live}
	if withLog {
		v.Log, err = s.fleet.JobLog(ctx, snap.Instance, j.ID, 0, live)
		switch {
		case errors.Is(err, store.ErrLogPruned):
			v.LogPruned = true
		case err != nil:
			v.LogErr = err.Error()
		}
	}
	return v, nil
}

// pollDone is htmx's status for "stop polling": sent once a job has finished,
// so its page stops asking.
const pollDone = 286

func (s *Server) jobRender(c *echo.Context, name string, withLog bool) error {
	v, err := s.jobView(c, withLog)
	if errors.Is(err, store.ErrNotFound) {
		return c.String(http.StatusNotFound, "no such job")
	}
	if err != nil {
		return err
	}
	code := http.StatusOK
	if name != "layout" && v.Job.State != jobs.Running {
		code = pollDone
	}
	return s.render(c, code, "job", name, v)
}

func (s *Server) job(c *echo.Context) error        { return s.jobRender(c, "layout", true) }
func (s *Server) jobPartial(c *echo.Context) error { return s.jobRender(c, "info", false) }
func (s *Server) jobLog(c *echo.Context) error     { return s.jobRender(c, "log", true) }

func (s *Server) deleteInstance(c *echo.Context) error {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		return c.String(http.StatusNotFound, "no such instance")
	}
	if err := s.store.DeleteInstance(c.Request().Context(), user(c), id); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	s.fleet.PollSoon()
	return c.Redirect(http.StatusSeeOther, "/instances")
}

// auditLimit is how many changes the audit page lists.
const auditLimit = 200

type auditView struct {
	Entries []store.AuditEntry
	Limit   int
}

func (s *Server) audit(c *echo.Context) error {
	es, err := s.store.Audit(c.Request().Context(), auditLimit)
	if err != nil {
		return err
	}
	return s.render(c, http.StatusOK, "audit", "layout", auditView{Entries: es, Limit: auditLimit})
}

// assetVersion changes whenever the static files do, so a browser that
// cached the old ones fetches the new ones after an upgrade.
var assetVersion = func() string {
	h := sha256.New()
	_ = fs.WalkDir(assets, "static", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := assets.ReadFile(path)
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

var funcs = template.FuncMap{
	// user is who is signed in; render replaces it per request.
	"user":  func() string { return "" },
	"asset": func() string { return assetVersion },
	"bytes": func(b uint64) string {
		const unit = 1024
		if b < unit {
			return fmt.Sprintf("%d B", b)
		}
		div, exp := uint64(unit), 0
		for n := b / unit; n >= unit; n /= unit {
			div *= unit
			exp++
		}
		return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
	},
	"pct": func(part, total uint64) int {
		if total == 0 {
			return 0
		}
		return int(part * 100 / total)
	},
	"ago": func(t time.Time) string {
		if t.IsZero() {
			return "never"
		}
		return duration(time.Since(t)) + " ago"
	},
	"age": func(t time.Time) string {
		if t.IsZero() {
			return "no base"
		}
		return duration(time.Since(t))
	},
	// span is a duration either way of now, for "due in" and "overdue".
	"span": func(d time.Duration) string {
		if d < 0 {
			d = -d
		}
		return duration(d)
	},
	// ts, tsp and clock show a time in UTC, in a <time> that time.js shows
	// in the browser's time zone instead when the user picks that.
	"ts": func(t time.Time) template.HTML { return timeTag(t, "") },
	"tsp": func(t *time.Time) template.HTML {
		if t == nil {
			return ""
		}
		return timeTag(*t, "")
	},
	// dur is how long from a to b, or until now while b is nil.
	"dur": func(a time.Time, b *time.Time) string {
		end := time.Now()
		if b != nil {
			end = *b
		}
		return duration(end.Sub(a))
	},
	"since": since,
	"short": func(id string) string {
		if len(id) > 8 {
			return id[:8]
		}
		return id
	},
	"clock": func(t time.Time) template.HTML { return timeTag(t, "clock") },
	"inc":   func(n int) int { return n + 1 },
	"key": func(k string) string {
		if len(k) > 8 {
			return k[:8]
		}
		return k
	},
	"text":  func(b []byte) string { return string(b) },
	"i64":   func(n int) int64 { return int64(n) },
	"octal": func(m uint32) string { return fmt.Sprintf("%04o", m) },
	"path":  url.PathEscape,
	// current is the stage a job is in, or the last it reached.
	"current": func(st []jobs.Stage) string {
		if len(st) == 0 {
			return ""
		}
		return st[len(st)-1].Name
	},
	// u converts zfs send's int64 byte counts for bytes.
	"u": func(n int64) uint64 {
		if n < 0 {
			return 0
		}
		return uint64(n)
	},
	// progress is -1 when zfs send gave no estimate.
	"progress": func(p replication.Progress) int {
		return int(p.Percent())
	},
}

// timeTag is t as a <time> element showing it in UTC: the date and time, or
// with format "clock" only the time of day.
func timeTag(t time.Time, format string) template.HTML {
	if t.IsZero() {
		return ""
	}
	t = t.UTC()
	shown, attr := t.Format("2006-01-02 15:04:05"), ""
	if format == "clock" {
		shown, attr = t.Format("15:04:05"), ` data-fmt="clock"`
	}
	return template.HTML(fmt.Sprintf(`<time datetime="%s"%s title="%s UTC">%s</time>`,
		t.Format(time.RFC3339), attr, t.Format("2006-01-02 15:04:05"), shown))
}

// since formats a stage's or a job's duration to the second below an hour,
// finer than duration: a history is read to compare one build with another.
// "" for none, so an empty cell stays empty.
func since(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < time.Second:
		return "<1s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

func duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}
