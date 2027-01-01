package acceptance

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"log"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	intake "github.com/CharitonMedia/togavsu-intake"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The acceptance suite on the real composed core (pkg/modulekit/coretest). The module is
// installed from its signed package, approved on the admin's Modules tab and served in
// this process from the deployment's own token, webhook secret and database login.
//
// Acceptance assertions remain enabled when a pinned-core capability is missing.
// Contributor gaps name the pending portion; no criterion is skipped for green.

type kit struct {
	*coretest.Core
	t                 *testing.T
	logs              *syncBuffer
	api               map[string]any
	signed            []byte
	priv              ed25519.PrivateKey
	now               time.Time
	clock             *time.Time // mutable module clock when set
	n                 int
	modToken          string
	modCore           string
	coreHTTP          *http.Client // optional loopback core transport fault injection
	web               *http.Client // stands in for servers outside Togavsu
	publicRequestStep func(string) // observe the current core-signed public request in tests
	frameCSRF         sync.Map     // real frame GET headers, in memory only
	srv               *intake.Server
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// newKit starts the core, serves the module and builds its signed package with a
// throwaway key, without installing it. now, when set, is the module clock.
func newKit(t *testing.T) *kit {
	t.Helper()
	return newKitAt(t, time.Time{})
}

func newKitAt(t *testing.T, now time.Time) *kit {
	t.Helper()
	c := newCore(t)
	k := &kit{Core: c, t: t, logs: &syncBuffer{}, now: now}
	if !now.IsZero() {
		clock := now
		k.clock = &clock
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("module log:\n%s", k.logs.String())
		}
	})
	c.Serve(intake.ID, func(m coretest.Module) http.Handler {
		k.modToken = m.Token
		k.modCore = m.CoreURL
		cfg := intake.Config{Core: m.CoreURL, Token: m.Token, WebhookSecret: m.WebhookSecret, DB: m.DB,
			SkewSeconds: 300, Log: log.New(k.logs, "", 0), HTTP: k.coreHTTP, Web: k.web}
		if k.clock != nil {
			cfg.Now = func() time.Time { return *k.clock }
		}
		k.srv = intake.New(cfg)
		handler := k.srv.Handler()
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if k.publicRequestStep != nil && r.Header.Get(modulekit.PublicStepHeader) != "" {
				k.publicRequestStep(r.Header.Get(modulekit.PublicStepHeader))
			}
			// Observe the actual core-supplied frame header for API drivers.
			// The separate raw-browser test must read its rendered hidden field.
			if r.Method == http.MethodGet && r.Header.Get(modulekit.FrameSessionCSRFHeader) != "" {
				k.frameCSRF.Store(r.URL.Query().Get("context"), r.Header.Get(modulekit.FrameSessionCSRFHeader))
			}
			handler.ServeHTTP(w, r)
		})
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, _, err := modulekit.BuildInstallable(priv, shipped(t))
	if err != nil {
		t.Fatal(err)
	}
	k.signed = signed
	k.priv = priv
	c.TrustKey("Intake test key", pub)
	r := c.NewClient().Do("GET", "/api/v1/openapi.json", nil)
	if r.Code != http.StatusOK {
		t.Fatalf("openapi: %d", r.Code)
	}
	if err := json.Unmarshal([]byte(r.Body), &k.api); err != nil {
		t.Fatal(err)
	}
	return k
}

// installed is newKit with the module installed and every permission approved.
func installed(t *testing.T) *kit {
	t.Helper()
	return installedAt(t, time.Time{})
}

func installedAt(t *testing.T, now time.Time) *kit {
	t.Helper()
	k := newKitAt(t, now)
	k.Install(k.signed)
	k.ApproveAll(intake.ID)
	return k
}

// has reports whether the core serves the operation at method and path.
func (k *kit) has(method, path string) bool {
	paths, _ := k.api["paths"].(map[string]any)
	ops, _ := paths[path].(map[string]any)
	_, ok := ops[strings.ToLower(method)]
	return ok
}

// shipped is the package as the repository ships it.
func shipped(t *testing.T) map[string][]byte {
	t.Helper()
	f, err := intake.Files()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// installable is the shipped package as the pinned core installs it, without the parts
// package/pending.yaml lists that the core refuses, and the parts it held back.
func installable(t *testing.T) (map[string][]byte, []modulekit.Held) {
	t.Helper()
	ip, err := modulekit.Installable(shipped(t))
	if err != nil {
		t.Fatal(err)
	}
	return ip.Files, ip.Held
}

// --- Calling the module as a viewer, through the core's /m/ route ---

// ctx is a context token for who on the module (matter for a matter screen), or "" when
// the core issues none to who.
func (k *kit) ctx(who, matter string) string {
	k.t.Helper()
	body := map[string]any{}
	if matter != "" {
		body["matter_id"] = matter
	}
	r := k.As(who).Do("POST", "/api/v1/modules/"+intake.ID+"/context-tokens", body)
	if r.Code != http.StatusCreated {
		return ""
	}
	tok, _ := r.JSON["token"].(string)
	return tok
}

// form is a multipart body: fields and at most one file in the field "file".
type form struct {
	fields   map[string]string
	fileName string
	data     []byte
}

// at adds the context token to a module path.
func at(path, tok string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return "/m/" + intake.ID + path + sep + "context=" + url.QueryEscape(tok)
}

// do calls the module's page or endpoint at path as who, the way the core's frame does:
// the request goes to the core's /m/intake/ route with the context token on the URL.
// body is nil, JSON, url.Values or *form. hdr are extra header pairs.
func (k *kit) do(who, method, path, matter string, body any, hdr ...string) coretest.Resp {
	k.t.Helper()
	tok := k.ctx(who, matter)
	if matter != "" && tok == "" {
		// The core refuses a context token on a matter the viewer cannot see.
		return coretest.Resp{Code: http.StatusNotFound, Body: `{"code":"not_found","message":"not found"}`, JSON: map[string]any{"code": "not_found"}}
	}
	return k.doTok(k.As(who), tok, method, path, body, hdr...)
}

func (k *kit) doTok(u *coretest.User, tok, method, path string, body any, hdr ...string) coretest.Resp {
	k.t.Helper()
	p := at(path, tok)
	csrf := ""
	if method != http.MethodGet && method != http.MethodHead {
		k.want(u.Do(http.MethodGet, at("/api/openapi.json", tok), nil), http.StatusOK)
		value, ok := k.frameCSRF.LoadAndDelete(tok)
		if !ok || value.(string) == "" {
			k.t.Fatal("authenticated module GET omitted frame session CSRF")
		}
		csrf = value.(string)
	}
	if f, ok := body.(*form); ok {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		for key, v := range f.fields {
			_ = w.WriteField(key, v)
		}
		if f.fileName != "" {
			part, _ := w.CreatePart(textproto.MIMEHeader{
				"Content-Disposition": []string{fmt.Sprintf(`form-data; name="file"; filename="%s"`, f.fileName)},
				"Content-Type":        []string{"application/pdf"},
			})
			_, _ = part.Write(f.data)
		}
		_ = w.Close()
		pairs := []string{"Content-Type", w.FormDataContentType(), "X-CSRF-Token", csrf}
		pairs = append(pairs, hdr...)
		return u.Raw(method, p, buf.Bytes(), pairs...)
	}
	if raw, ok := body.([]byte); ok {
		return u.Raw(method, p, raw, append([]string{"Content-Type", "application/octet-stream", "X-CSRF-Token", csrf}, hdr...)...)
	}
	// Use the real module-scoped frame token for session writes. The raw
	// browser regression separately uses only the rendered hidden csrf field.
	if method != http.MethodGet && method != http.MethodHead {
		hdr = append([]string{"X-CSRF-Token", csrf}, hdr...)
	}
	return u.Do(method, p, body, hdr...)
}

// want fails the test unless r has status code.
func (k *kit) want(r coretest.Resp, code int) coretest.Resp {
	k.t.Helper()
	if r.Code != code {
		k.t.Fatalf("status %d, want %d: %s", r.Code, code, r.Body)
	}
	return r
}

// wantOne fails unless r is one of codes.
func (k *kit) wantOne(r coretest.Resp, codes ...int) coretest.Resp {
	k.t.Helper()
	for _, c := range codes {
		if r.Code == c {
			return r
		}
	}
	k.t.Fatalf("status %d, want one of %v: %s", r.Code, codes, r.Body)
	return r
}

// decode reads r's JSON body into v.
func (k *kit) decode(r coretest.Resp, v any) {
	k.t.Helper()
	if err := json.Unmarshal([]byte(r.Body), v); err != nil {
		k.t.Fatalf("not JSON (%d): %s", r.Code, r.Body)
	}
}

// str reads a string field or fails.
func (k *kit) str(r coretest.Resp, key string) string {
	k.t.Helper()
	s, _ := r.JSON[key].(string)
	if s == "" {
		k.t.Fatalf("no %s in %d %s", key, r.Code, r.Body)
	}
	return s
}

// code is the problem code on r.
func (k *kit) code(r coretest.Resp) string {
	k.t.Helper()
	s, _ := r.JSON["code"].(string)
	return s
}

// ids reads id from each object in the named JSON array.
func (k *kit) ids(r coretest.Resp, field string) []string {
	k.t.Helper()
	raw, ok := r.JSON[field].([]any)
	if !ok {
		k.t.Fatalf("no %s array in %s", field, r.Body)
	}
	var out []string
	for _, item := range raw {
		m, _ := item.(map[string]any)
		id, _ := m["id"].(string)
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// moduleCount runs a counting query on the module's own schema as its own login.
func (k *kit) moduleCount(q string, args ...any) int {
	k.t.Helper()
	var n int
	if err := k.ModuleDB(intake.ID).QueryRow(q, args...).Scan(&n); err != nil {
		k.t.Fatalf("%s: %v", q, err)
	}
	return n
}

// moduleString scans one text column from the module schema.
func (k *kit) moduleString(q string, args ...any) string {
	k.t.Helper()
	var s string
	if err := k.ModuleDB(intake.ID).QueryRow(q, args...).Scan(&s); err != nil {
		k.t.Fatalf("%s: %v", q, err)
	}
	return s
}

// seq is a short unique suffix for synthetic emails and phones in one kit.
func (k *kit) seq() int {
	k.n++
	return k.n
}
