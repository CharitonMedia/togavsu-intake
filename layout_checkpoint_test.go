package intake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// A core that takes the layout call and never answers must not hold the screen: past
// layoutLookupWait the screen draws in the manifest's order with no setup bar.
func TestLayoutStalledCoreFallsBackWithinTheWait(t *testing.T) {
	release := make(chan struct{})
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer core.Close()
	defer close(release)
	s := New(Config{Core: core.URL, Token: layoutModuleToken})
	start := time.Now()
	body := drawCall(t, s, "")
	took := time.Since(start)
	if took > layoutLookupWait+durationSeconds(two) {
		t.Fatalf("screen took %s with a stalled core; the wait is %s", took, layoutLookupWait)
	}
	if got := strings.Join(panelOrder(body), " "); got != "summary portal conflicts next" {
		t.Fatalf("fallback order %q", got)
	}
	if strings.Contains(body, "page-setups") {
		t.Fatal("fallback drew the setup bar")
	}
}

// settingsData is the Intake settings screen for a staff viewer: the admin-only
// Module settings panel draws nothing for them.
func settingsData(t testing.TB) map[string]any {
	return map[string]any{"Title": "Intake settings", "Context": layoutContextToken, "CSRF": testToken(t), "Admin": false,
		"DirectoryMessage": "Online intake is on.", "FeesAvailable": true, "StandardFee": "Not set", "EmergencyFee": "Not set"}
}

// arrangementCore answers every layout read with the panels of page in the order and
// hidden state given.
func arrangementCore(t *testing.T, page string, hidden map[string]bool) *httptest.Server {
	t.Helper()
	pages, _ := declaredLayouts()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := modulekit.LayoutArrangement{Page: modulekit.LayoutPageID(ID, page), SetupLimit: 10, CanSave: true}
		for i, p := range pages[page].Panels {
			a.Panels = append(a.Panels, modulekit.LayoutPanel{ID: p.ID, Title: p.Title, Column: "main", Side: p.Side, Hidden: hidden[p.ID], Order: i})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a)
	}))
}

func panelHTML(body, id string) string {
	i := strings.Index(body, `id="panel-`+id+`"`)
	if i < 0 {
		return ""
	}
	rest := body[i:]
	if j := strings.Index(rest, "</section>"); j >= 0 {
		return rest[:j]
	}
	return rest
}

// Customize only moves past panels the viewer sees: on Settings, staff get no Move down
// on Consultation fees (the admin-only panel after it draws nothing for them), and the
// hidden list never offers that panel.
func TestLayoutCustomizeSkipsPanelsNotDrawn(t *testing.T) {
	draw := func(core *httptest.Server) string {
		s := New(Config{Core: core.URL, Token: layoutModuleToken})
		r := httptest.NewRequest(http.MethodGet, "/settings?context="+layoutContextToken+"&edit=1", nil)
		w := httptest.NewRecorder()
		s.renderScreen(w, r, viewer{Roles: []string{"staff"}, Token: layoutContextToken}, http.StatusOK, "settings", layoutSettings, "/settings", settingsData(t), false)
		return w.Body.String()
	}
	core := arrangementCore(t, layoutSettings, nil)
	defer core.Close()
	body := draw(core)
	if got := strings.Join(panelOrder(body), " "); got != "online areas words fees" {
		t.Fatalf("staff settings panels %q", got)
	}
	fees := panelHTML(body, "fees")
	if strings.Contains(fees, `value="down"`) || !strings.Contains(fees, `value="up"`) {
		t.Fatalf("fees panel buttons should move up only: %s", fees)
	}
	hiddenCore := arrangementCore(t, layoutSettings, map[string]bool{"module": true})
	defer hiddenCore.Close()
	body = draw(hiddenCore)
	if strings.Contains(body, "Module settings") {
		t.Fatal("the hidden list offers a panel staff can't see")
	}
}

// A screen opened with the context token in the header only still gives the setup
// bar, the Customize forms and the return address that verified token.
func TestLayoutHeaderOnlyTokenReachesTheForms(t *testing.T) {
	fake := &fakeLayoutCore{order: []string{"summary", "portal", "conflicts", "next"}, hidden: map[string]bool{}}
	core := httptest.NewServer(fake)
	defer core.Close()
	s := New(Config{Core: core.URL, Token: layoutModuleToken})
	r := httptest.NewRequest(http.MethodGet, "/phone-intake/call-1?edit=1", nil)
	r.Header.Set(contextHeader, layoutContextToken)
	w := httptest.NewRecorder()
	s.renderScreen(w, r, viewer{Roles: []string{"staff"}, Token: layoutContextToken}, http.StatusOK, "phone_detail", layoutCall, r.URL.Path, callData(t), false)
	body := w.Body.String()
	if !strings.Contains(body, `name="context" value="`+layoutContextToken+`"`) {
		t.Fatal("layout forms lack the verified token")
	}
	if !strings.Contains(body, `name="back" value="/m/intake/phone-intake/call-1?context=`+layoutContextToken+`"`) {
		t.Fatal("return address lacks the verified token")
	}
}

// The layout forms refuse a request whose address or header names another person than
// the form's token, and refuse a token the core does not accept.
func TestLayoutFormsRefuseConflictingTokens(t *testing.T) {
	fake, h, done := newLayoutAPI(t)
	defer done()
	other := testToken(t)
	post := func(query, header string) int {
		form := url.Values{"context": {fake.ctx}, "page": {layoutCall}, "back": {"/m/intake/phone-intake/call-1"}, "panel": {"summary"}, "op": {"hide"}}
		r := httptest.NewRequest(http.MethodPost, "/layout/panel"+query, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if header != "" {
			r.Header.Set(contextHeader, header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if got := post("?context="+other, ""); got != http.StatusForbidden {
		t.Errorf("another token on the address answered %d", got)
	}
	if got := post("", other); got != http.StatusForbidden {
		t.Errorf("another token in the header answered %d", got)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("the core changed a layout for a refused form: %v", fake.calls)
	}
	if got := post("", fake.ctx); got != http.StatusSeeOther {
		t.Errorf("the same token in the header answered %d", got)
	}
	fake.verify = http.StatusUnauthorized
	if got := post("", ""); got != http.StatusUnauthorized {
		t.Errorf("a refused token answered %d", got)
	}
}

// The caller's Idempotency-Key reaches the core on every layout write, and none is
// sent on a read.
func TestLayoutAPIForwardsIdempotencyKey(t *testing.T) {
	fake, h, done := newLayoutAPI(t)
	defer done()
	key := testToken(t)
	r := httptest.NewRequest(http.MethodPost, "/api/layouts/call/panels/summary/down", strings.NewReader(`{"past":"portal"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(contextHeader, fake.ctx)
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || len(fake.keys) != 1 || fake.keys[0] != key {
		t.Fatalf("answered %d, core saw keys %v", w.Code, fake.keys)
	}
	fake.keys = nil
	layoutRequest(t, h, fake.ctx, "GET", "/api/layouts/call", "")
	if len(fake.keys) != 1 || fake.keys[0] != "" {
		t.Fatalf("a read sent keys %v", fake.keys)
	}
	doc := New(Config{}).openapiDoc()
	paths := doc["paths"].(map[string]map[string]any)
	for path, ops := range paths {
		if !strings.HasPrefix(path, "/api/layouts/") {
			continue
		}
		for method, raw := range ops {
			op := raw.(map[string]any)
			params, _ := op["parameters"].([]map[string]any)
			has := false
			for _, p := range params {
				if p["name"] == "Idempotency-Key" && p["in"] == "header" && p["required"] == false {
					has = true
				}
			}
			if has != (method != "get") {
				t.Errorf("%s %s Idempotency-Key listed %v", method, path, has)
			}
		}
	}
}

// conflict, idempotency_conflict and scope_denied keep their codes, and a context check
// the core could not answer is core_unavailable, not a sign-in error.
func TestLayoutAPIMapsMoreCoreErrors(t *testing.T) {
	fake, h, done := newLayoutAPI(t)
	defer done()
	for _, c := range []struct {
		status int
		code   string
		want   int
	}{
		{http.StatusConflict, "conflict", http.StatusConflict},
		{http.StatusConflict, "idempotency_conflict", http.StatusConflict},
		{http.StatusForbidden, "scope_denied", http.StatusForbidden},
	} {
		fake.status, fake.answer = c.status, `{"code":"`+c.code+`","message":"Core says `+c.code+`."}`
		w := layoutRequest(t, h, fake.ctx, "POST", "/api/layouts/call/setups/s-1/rename", `{"name":"Morning"}`)
		var body struct{ Code, Message string }
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != c.want || body.Code != c.code || body.Message != "Core says "+c.code+"." {
			t.Errorf("core %s: answered %d %+v", c.code, w.Code, body)
		}
	}
	fake.status, fake.answer = http.StatusOK, `{"acknowledged":true}`
	fake.verify = http.StatusServiceUnavailable
	if w := layoutRequest(t, h, fake.ctx, "GET", "/api/layouts/call", ""); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "core_unavailable") {
		t.Errorf("a failing context check answered %d %s", w.Code, w.Body.String())
	}
	fake.verify = http.StatusUnauthorized
	if w := layoutRequest(t, h, fake.ctx, "GET", "/api/layouts/call", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("a refused token answered %d", w.Code)
	}
	// A core that can't be reached at all is core_unavailable too.
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	offline := New(Config{Core: gone.URL, Token: fake.module}).Handler()
	if w := layoutRequest(t, offline, fake.ctx, "GET", "/api/layouts/call", ""); w.Code != http.StatusBadGateway {
		t.Errorf("an unreachable core answered %d", w.Code)
	}
}

// When the frame hands the page a fresh context token, the setup bar, the Customize
// forms, their return addresses and the Customize and Done links take it.
func TestLayoutControlsTakeARefreshedToken(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	fake, h, done := newLayoutAPI(t)
	defer done()
	old, fresh := testToken(t), fake.ctx
	dir := t.TempDir()
	script := `
const fs = require('node:fs'), vm = require('node:vm');
const [app, oldTok, fresh] = process.argv.slice(2);
const inputs = {context: [{value: oldTok}, {value: oldTok}], back: [{value: '/m/intake/home?context=' + oldTok + '&view=open'}]};
const links = [{href: '/m/intake/home?context=' + oldTok + '&edit=1', setAttribute(k, v) { this.href = v; }, getAttribute() { return this.href; }}];
let listener;
const parent = {};
const window = {parent, addEventListener(name, fn) { if (name === 'message') listener = fn; }};
const document = {baseURI: 'https://firm.example/m/intake/home', addEventListener() {},
  querySelectorAll(sel) { if (sel.includes('name="context"')) return inputs.context; if (sel.includes('name="back"')) return inputs.back; if (sel.includes('edit-layout')) return links; return []; }};
vm.runInNewContext(fs.readFileSync(app, 'utf8'), {window, document, URL, URLSearchParams});
listener({source: {}, origin: 'https://firm.example', data: {type: 'togavsu:context.token', token: 'stranger'}});
if (inputs.context[0].value !== oldTok) throw new Error('took a token from another window');
listener({source: parent, origin: 'https://firm.example', data: {type: 'togavsu:context.token', token: fresh}});
const back = new URL(inputs.back[0].value, 'https://firm.example');
const link = new URL(links[0].href, 'https://firm.example');
if (inputs.context.some(i => i.value !== fresh)) throw new Error('form context not refreshed');
if (back.searchParams.get('context') !== fresh || back.searchParams.get('view') !== 'open') throw new Error('back not refreshed');
if (link.searchParams.get('context') !== fresh || link.searchParams.get('edit') !== '1') throw new Error('link not refreshed');
`
	path := filepath.Join(dir, "refresh.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := filepath.Abs(filepath.Join("pages", "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, app, old, fresh).CombinedOutput(); err != nil {
		t.Fatalf("refresh check failed: %v\n%s", err, out)
	}
	// The refreshed form round-trips through the layout form handler and returns to
	// the screen on the fresh token.
	form := url.Values{"context": {fresh}, "page": {layoutHome}, "back": {"/m/intake/home?context=" + fresh + "&view=open"}, "edit": {"1"}, "panel": {"leads"}, "op": {"up"}}
	r := httptest.NewRequest(http.MethodPost, "/layout/panel", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	loc, _ := url.Parse(w.Header().Get("Location"))
	if w.Code != http.StatusSeeOther || loc == nil || loc.Query().Get("context") != fresh || loc.Query().Get("view") != "open" || loc.Query().Get("edit") != "1" {
		t.Fatalf("round trip answered %d %q", w.Code, w.Header().Get("Location"))
	}
	if len(fake.calls) != 1 || !strings.HasSuffix(fake.calls[0], "/layout-pages/home/panels/leads/up") {
		t.Fatalf("core saw %v", fake.calls)
	}
}
