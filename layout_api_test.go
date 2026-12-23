package intake

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// layoutAPICore is a fake core for the layout endpoints: it verifies the context token
// as a staff viewer, records each layout call, and answers what the test sets.
type layoutAPICore struct {
	mu     sync.Mutex
	module string
	ctx    string
	status int
	answer string
	calls  []string
	bodies []string
	keys   []string
	// verify, when set, is the status the context check answers instead of a staff viewer.
	verify int
}

func (f *layoutAPICore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.module {
		http.Error(w, `{"code":"unauthenticated","message":"bad module token"}`, http.StatusUnauthorized)
		return
	}
	if r.URL.Path == "/api/v1/modules/intake/context-tokens/verify" {
		w.Header().Set("Content-Type", "application/json")
		if f.verify != 0 {
			w.WriteHeader(f.verify)
			_, _ = io.WriteString(w, `{"code":"refused","message":"no"}`)
			return
		}
		// The test's token is staff member u-staff; any other token is someone else.
		user := "u-staff"
		if tok := r.Header.Get("X-Togavsu-Context-Token"); tok != f.ctx {
			user = "u-other-" + tok
		}
		_, _ = io.WriteString(w, `{"viewer_user_id":"`+user+`","roles":["staff"]}`)
		return
	}
	if r.Header.Get("X-Togavsu-Context-Token") != f.ctx {
		http.Error(w, `{"code":"unauthenticated","message":"bad context token"}`, http.StatusUnauthorized)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.bodies = append(f.bodies, string(raw))
	f.keys = append(f.keys, r.Header.Get("Idempotency-Key"))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(f.status)
	_, _ = io.WriteString(w, f.answer)
}

func newLayoutAPI(t *testing.T) (*layoutAPICore, http.Handler, func()) {
	t.Helper()
	fake := &layoutAPICore{module: testToken(t), ctx: testToken(t), status: http.StatusOK, answer: `{"acknowledged":true}`}
	core := httptest.NewServer(fake)
	return fake, New(Config{Core: core.URL, Token: fake.module}).Handler(), core.Close
}

func layoutRequest(t *testing.T, h http.Handler, ctx, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, path, rd)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set(contextHeader, ctx)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Each layout endpoint calls the matching core layout API as the viewer, forwards the
// body, and answers the core's JSON unchanged.
func TestLayoutAPIRoutesCallTheCore(t *testing.T) {
	fake, h, done := newLayoutAPI(t)
	defer done()
	base := "/api/v1/modules/intake/layout-pages/call"
	cases := []struct {
		method, path, body, core, coreBody string
	}{
		{"GET", "/api/layouts/call", "", "GET " + base, ""},
		{"POST", "/api/layouts/call/panels/summary/down", `{"past":"portal"}`, "POST " + base + "/panels/summary/down", `"past":"portal"`},
		{"POST", "/api/layouts/call/panels/next/hide", "", "POST " + base + "/panels/next/hide", `"past":""`},
		{"POST", "/api/layouts/call/setups", `{"name":"Morning","default":true}`, "POST " + base + "/setups", `"default":true`},
		{"POST", "/api/layouts/call/setups/s-1/apply", "", "POST " + base + "/setups/s-1/apply", ""},
		{"POST", "/api/layouts/call/setups/s-1/default", "", "POST " + base + "/setups/s-1/default", ""},
		{"POST", "/api/layouts/call/setups/s-1/rename", `{"name":"Calls"}`, "POST " + base + "/setups/s-1/rename", `"name":"Calls"`},
		{"POST", "/api/layouts/call/setups/s-1/overwrite", "", "POST " + base + "/setups/s-1/overwrite", ""},
		{"DELETE", "/api/layouts/call/setups/s-1", "", "DELETE " + base + "/setups/s-1", ""},
		{"POST", "/api/layouts/call/reset", `{"setup_id":"s-2"}`, "POST " + base + "/reset", `"setup_id":"s-2"`},
		{"POST", "/api/layouts/call/role-layout", `{"role":"staff"}`, "POST " + base + "/role-layout", `"role":"staff"`},
	}
	for _, c := range cases {
		fake.calls, fake.bodies = nil, nil
		w := layoutRequest(t, h, fake.ctx, c.method, c.path, c.body)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"acknowledged":true}` {
			t.Errorf("%s %s answered %d %s", c.method, c.path, w.Code, w.Body.String())
			continue
		}
		if len(fake.calls) != 1 || fake.calls[0] != c.core {
			t.Errorf("%s %s called the core with %v, want %s", c.method, c.path, fake.calls, c.core)
			continue
		}
		if !strings.Contains(fake.bodies[0], c.coreBody) {
			t.Errorf("%s %s sent %q, want it to hold %q", c.method, c.path, fake.bodies[0], c.coreBody)
		}
	}
	// The arrangement the core answers comes back as is.
	fake.answer = `{"page":"m.intake.call","panels":[{"id":"portal","title":"Portal","column":"main","hidden":false,"order":0}],"setups":[],"setup_limit":10,"can_save":true}`
	w := layoutRequest(t, h, fake.ctx, "GET", "/api/layouts/call", "")
	if strings.TrimSpace(w.Body.String()) != fake.answer {
		t.Fatalf("arrangement changed on the way: %s", w.Body.String())
	}
}

// The core's refusals keep their code and message in Intake's error shape.
func TestLayoutAPIMapsCoreErrors(t *testing.T) {
	fake, h, done := newLayoutAPI(t)
	defer done()
	cases := []struct {
		status int
		code   string
		want   int
	}{
		{http.StatusUnprocessableEntity, "validation", http.StatusUnprocessableEntity},
		{http.StatusForbidden, "forbidden", http.StatusForbidden},
		{http.StatusNotFound, "not_found", http.StatusNotFound},
		{http.StatusConflict, "layout_limit", http.StatusConflict},
	}
	for _, c := range cases {
		fake.status, fake.answer = c.status, `{"code":"`+c.code+`","message":"Core says `+c.code+`."}`
		w := layoutRequest(t, h, fake.ctx, "POST", "/api/layouts/call/setups", `{"name":"Morning"}`)
		var body struct{ Code, Message string }
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != c.want || body.Message != "Core says "+c.code+"." {
			t.Errorf("core %d %s: answered %d %+v", c.status, c.code, w.Code, body)
		}
		if c.code == "layout_limit" && body.Code != "layout_limit" {
			t.Errorf("layout_limit code became %q", body.Code)
		}
	}
	fake.status, fake.answer = http.StatusInternalServerError, `{"code":"internal","message":"down"}`
	if w := layoutRequest(t, h, fake.ctx, "GET", "/api/layouts/call", ""); w.Code != http.StatusBadGateway {
		t.Errorf("a failing core answered %d", w.Code)
	}
}

// Only the pages the manifest declares, and only the six panel changes, are accepted;
// the core is not called for anything else.
func TestLayoutAPIUnknownPageAndOp(t *testing.T) {
	fake, h, done := newLayoutAPI(t)
	defer done()
	for _, path := range []string{"/api/layouts/nope", "/api/layouts/m.other.page"} {
		if w := layoutRequest(t, h, fake.ctx, "GET", path, ""); w.Code != http.StatusNotFound {
			t.Errorf("GET %s answered %d", path, w.Code)
		}
	}
	if w := layoutRequest(t, h, fake.ctx, "POST", "/api/layouts/call/panels/summary/spin", ""); w.Code != http.StatusNotFound {
		t.Errorf("unknown op answered %d", w.Code)
	}
	if w := layoutRequest(t, h, fake.ctx, "POST", "/api/layouts/call/setups", `{"name":`); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad JSON answered %d", w.Code)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("the core was called: %v", fake.calls)
	}
}

// With no core address the endpoints answer Intake's usual core-unavailable error.
func TestLayoutAPINoCore(t *testing.T) {
	s := New(Config{})
	ctx := testToken(t)
	r := httptest.NewRequest(http.MethodGet, "/api/layouts/call", nil)
	r.Header.Set(contextHeader, ctx)
	// The guard needs a core to verify the viewer, so call the endpoint behind a mux
	// with the viewer already known.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/layouts/{page}", func(w http.ResponseWriter, r *http.Request) {
		s.layoutAPI(false, nil)(w, r, viewer{Token: ctx, Roles: []string{"staff"}})
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "core_unavailable") {
		t.Fatalf("no core answered %d %s", rec.Code, rec.Body.String())
	}
}
