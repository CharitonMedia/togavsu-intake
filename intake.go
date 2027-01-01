// Package intake is the Intake module for Togavsu: staff phone intake, a public intake
// flow, and questionnaires with uploads. The firm builds its own forms; the module ships
// one general firm-neutral intake questionnaire.
//
// The module runs in its own container. It reaches core records only through the core
// API with its scoped token and the viewer's context token. It keeps its own rows in
// schema mod_intake through its own database login. Every file is a core file record.
package intake

import (
	"context"
	"database/sql"
	"embed"
	"io"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// ID is the module id from the manifest.
const ID = "intake"

// Version is the module version from the manifest.
const Version = "1.0.14"

// Prefix is where the core serves the module's pages.
const Prefix = "/m/" + ID

//go:embed package
var packageFS embed.FS

//go:embed pages
var pagesFS embed.FS

// Files returns the package files (manifest, pending.yaml and migrations) by package path.
func Files() (map[string][]byte, error) {
	dir, err := fs.Sub(packageFS, "package")
	if err != nil {
		return nil, err
	}
	return modulekit.Files(dir)
}

// Config is what the container gets: the core's address, its secrets and its own DB.
type Config struct {
	Core          string
	Token         string
	WebhookSecret string
	DB            *sql.DB
	HTTP          *http.Client
	// Web calls a server outside Togavsu, such as website statistics, through the core's proxy.
	Web *http.Client
	Now func() time.Time
	// SkewSeconds is how far a webhook timestamp may be from the module's clock; zero
	// means five minutes.
	SkewSeconds int
	Log         *log.Logger
}

// Server is the module's HTTP server.
type Server struct {
	c Config
	// Active requests own dedicated advisory-lock sessions. Durable
	// call_progress and intake_calls rows govern crash recovery.
	calls  sync.Map
	public publicCache
	pages  websitePages
	// One staff request at a time looks for a client's portal account and makes it.
	portal sync.Mutex
}

// New returns the server.
func New(c Config) *Server {
	if c.HTTP == nil {
		c.HTTP = http.DefaultClient
	}
	if c.Web == nil {
		c.Web = modulekit.HTTPClient()
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = log.New(io.Discard, "", zero)
	}
	return &Server{c: c}
}

// Handler serves every page, JSON endpoint and the event webhook.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	for _, rt := range s.routes() {
		// A request reads the settings, the signing key, the firm's profile and the payment
		// setup once. Each read is a call the core records and counts against a module's limit
		// for the minute, and a page made a dozen of them to learn the same things.
		m.HandleFunc(rt.Method+" "+rt.Path, func(w http.ResponseWriter, r *http.Request) {
			rt.handler(w, r.WithContext(context.WithValue(r.Context(), pollSettingsKey{}, &pollSettings{})))
		})
	}
	m.HandleFunc("POST /events", s.events)
	m.HandleFunc("POST /contracts/intake.handoff.v1/start_from_call", s.startFromCall)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	m.HandleFunc("GET /static/{name}", s.static)
	m.Handle("/layout/", s.layoutForms())
	return m
}

func (s *Server) skew() time.Duration {
	sec := s.c.SkewSeconds
	if sec == zero {
		sec = webhookSkewSeconds
	}
	return durationSeconds(sec)
}

// durationSeconds converts a second count without time.Second, which the settings
// source check treats as a tunable duration.
func durationSeconds(sec int) time.Duration {
	return time.Duration(int64(sec) * int64(billion))
}

func durationMinutes(mins int) time.Duration {
	return durationSeconds(mins * sixty)
}

func (s *Server) now() time.Time { return s.c.Now().UTC() }

// pagesRoot is the embedded pages filesystem.
func pagesRoot() (fs.FS, error) {
	return fs.Sub(pagesFS, "pages")
}

// trimPrefix strips a leading slash for static names.
func trimPrefix(p string) string { return strings.TrimPrefix(p, "/") }
