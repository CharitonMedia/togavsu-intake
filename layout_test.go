package intake

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// screenTemplates maps each layout page to the template that draws it.
var screenTemplates = map[string]string{
	layoutHome: "home", layoutLead: "lead", layoutPhone: "phone", layoutCall: "phone_detail",
	layoutQuestionnaires: "matter_q", layoutForms: "forms", layoutForm: "form", layoutAnswers: "answers", layoutReview: "review", layoutSettings: "settings",
}

func TestLayoutPagesDeclaredAndDrawn(t *testing.T) {
	pages, err := declaredLayouts()
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != len(screenTemplates) {
		t.Fatalf("manifest declares %d layout pages, screens draw %d", len(pages), len(screenTemplates))
	}
	tpl, err := pageTemplates()
	if err != nil {
		t.Fatal(err)
	}
	for id, name := range screenTemplates {
		p, ok := pages[id]
		if !ok {
			t.Fatalf("layout page %s missing from the manifest", id)
		}
		if tpl.Lookup(name) == nil {
			t.Fatalf("no template %s", name)
		}
		for _, panel := range p.Panels {
			if tpl.Lookup(name+"."+panel.ID) == nil {
				t.Errorf("page %s panel %s has no template %s.%s", id, panel.ID, name, panel.ID)
			}
		}
	}
}

// testToken builds a fake token at runtime, so no token sits in the test source.
func testToken(t testing.TB) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// Fake module and context tokens for this test binary, made at start.
var (
	layoutModuleToken  = mustToken()
	layoutContextToken = mustToken()
)

func mustToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// callData is a synthetic saved call for the phone_detail screen.
func callData(t testing.TB) map[string]any {
	return map[string]any{"Title": "Intake call saved", "Context": layoutContextToken, "CSRF": testToken(t), "Caller": "Avery Sample",
		"Call": map[string]any{}, "ID": "call-1", "Portal": "Portal account not made yet.", "Retry": "/api/phone-intake/call-1/portal-retry",
		"Payment": "Check", "Hits": []map[string]any{{"name": "Riley Placeholder"}}}
}

var panelRE = regexp.MustCompile(`data-panel="([a-z-]+)"`)

func panelOrder(body string) []string {
	var out []string
	for _, m := range panelRE.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func drawCall(t *testing.T, s *Server, query string) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/phone-intake/call-1?context="+layoutContextToken+query, nil)
	w := httptest.NewRecorder()
	s.renderScreen(w, r, viewer{UserID: "u-staff", Roles: []string{"staff"}, Token: layoutContextToken}, http.StatusOK, "phone_detail", layoutCall, r.URL.Path, callData(t), false)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestLayoutFallbackDrawsDeclaredOrder(t *testing.T) {
	// No core: the screen still draws, in the manifest's order, with no setup bar.
	s := New(Config{})
	body := drawCall(t, s, "&edit=1")
	if got := strings.Join(panelOrder(body), " "); got != "summary portal conflicts next" {
		t.Fatalf("fallback order %q", got)
	}
	if strings.Contains(body, "page-setups") || strings.Contains(body, `name="op"`) {
		t.Fatal("fallback drew layout controls")
	}
	if !strings.Contains(body, "Riley Placeholder") || !strings.Contains(body, "Make it now") && !strings.Contains(body, ">Retry<") {
		t.Fatalf("fallback lost panel content: %s", body)
	}
	// A core that refuses also falls back.
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"internal","message":"down"}`, http.StatusInternalServerError)
	}))
	defer core.Close()
	s = New(Config{Core: core.URL, Token: layoutModuleToken})
	if got := strings.Join(panelOrder(drawCall(t, s, "")), " "); got != "summary portal conflicts next" {
		t.Fatalf("order with a failing core %q", got)
	}
}

// fakeLayoutCore keeps one viewer's arrangement of the call screen and answers the
// module layout API the way the core does.
type fakeLayoutCore struct {
	mu     sync.Mutex
	order  []string
	hidden map[string]bool
	ops    []string
}

func (f *fakeLayoutCore) arrangement() modulekit.LayoutArrangement {
	pages, _ := declaredLayouts()
	titles := map[string]string{}
	for _, p := range pages[layoutCall].Panels {
		titles[p.ID] = p.Title
	}
	a := modulekit.LayoutArrangement{Page: modulekit.LayoutPageID(ID, layoutCall), SetupLimit: 10, CanSave: true,
		Options: []modulekit.LayoutSetup{{ID: modulekit.LayoutStandard, Name: "Standard", Current: true}}}
	for i, id := range f.order {
		a.Panels = append(a.Panels, modulekit.LayoutPanel{ID: id, Title: titles[id], Column: "main", Hidden: f.hidden[id], Order: i})
	}
	return a
}

func (f *fakeLayoutCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	base := "/api/v1/modules/intake/layout-pages/" + layoutCall
	if r.URL.Path == "/api/v1/modules/intake/context-tokens/verify" && r.Header.Get("Authorization") == "Bearer "+layoutModuleToken && r.Header.Get("X-Togavsu-Context-Token") == layoutContextToken {
		// The layout forms check the viewer before the change, as every screen does.
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"viewer_user_id":"u-staff","roles":["staff"]}`))
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+layoutModuleToken || r.Header.Get("X-Togavsu-Context-Token") != layoutContextToken || !strings.HasPrefix(r.URL.Path, base) {
		http.Error(w, `{"code":"forbidden","message":"no"}`, http.StatusForbidden)
		return
	}
	if rest := strings.TrimPrefix(r.URL.Path, base); strings.HasPrefix(rest, "/panels/") && r.Method == http.MethodPost {
		parts := strings.Split(strings.TrimPrefix(rest, "/panels/"), "/")
		panel, op := parts[0], parts[1]
		f.ops = append(f.ops, panel+":"+op)
		i := -1
		for j, id := range f.order {
			if id == panel {
				i = j
			}
		}
		switch op {
		case modulekit.PanelDown:
			if i >= 0 && i+1 < len(f.order) {
				f.order[i], f.order[i+1] = f.order[i+1], f.order[i]
			}
		case modulekit.PanelUp:
			if i > 0 {
				f.order[i], f.order[i-1] = f.order[i-1], f.order[i]
			}
		case modulekit.PanelHide:
			f.hidden[panel] = true
		case modulekit.PanelShow:
			delete(f.hidden, panel)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(f.arrangement())
}

func TestLayoutFollowsCoreAndCustomizeRoundTrip(t *testing.T) {
	fake := &fakeLayoutCore{order: []string{"summary", "portal", "conflicts", "next"}, hidden: map[string]bool{}}
	core := httptest.NewServer(fake)
	defer core.Close()
	s := New(Config{Core: core.URL, Token: layoutModuleToken})

	body := drawCall(t, s, "")
	if got := strings.Join(panelOrder(body), " "); got != "summary portal conflicts next" {
		t.Fatalf("standard order %q", got)
	}
	if !strings.Contains(body, `id="page-setups"`) || !strings.Contains(body, `href="/ui/static/app.css"`) || strings.Contains(body, `name="op"`) {
		t.Fatal("screen lacks the setup bar or core stylesheet, or shows Customize buttons outside Customize")
	}
	edit := drawCall(t, s, "&edit=1")
	if !strings.Contains(edit, `action="/m/intake/layout/panel"`) || !strings.Contains(edit, `value="down"`) {
		t.Fatalf("Customize lacks panel buttons: %s", edit)
	}

	// The Customize form posts to the module's form handler, which changes the layout
	// through the core as the viewer and sends the frame back to the screen.
	h := s.Handler()
	post := func(panel, op, past string) {
		t.Helper()
		form := url.Values{"context": {layoutContextToken}, "page": {layoutCall}, "back": {"/m/intake/phone-intake/call-1?context=" + layoutContextToken},
			"edit": {"1"}, "panel": {panel}, "op": {op}, "past": {past}}
		r := httptest.NewRequest(http.MethodPost, "/layout/panel", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/m/intake/phone-intake/call-1?") || !strings.Contains(w.Header().Get("Location"), "edit=1") {
			t.Fatalf("panel op answered %d %q", w.Code, w.Header().Get("Location"))
		}
	}
	post("summary", modulekit.PanelDown, "portal")
	post("next", modulekit.PanelHide, "")
	if strings.Join(fake.ops, " ") != "summary:down next:hide" {
		t.Fatalf("core saw %v", fake.ops)
	}
	body = drawCall(t, s, "")
	if got := strings.Join(panelOrder(body), " "); got != "portal summary conflicts" {
		t.Fatalf("order after Customize %q", got)
	}
	if strings.Contains(body, "Take another call") {
		t.Fatal("hidden panel still drawn")
	}
	if edit := drawCall(t, s, "&edit=1"); !strings.Contains(edit, `id="hidden-panels"`) || !strings.Contains(edit, "Next steps") {
		t.Fatal("Customize does not list the hidden panel")
	}
}

func TestLayoutPhoneFormKeepsHiddenSections(t *testing.T) {
	pages, _ := declaredLayouts()
	// A core that answers the phone page with Payment hidden.
	phone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := modulekit.LayoutArrangement{Page: modulekit.LayoutPageID(ID, layoutPhone), SetupLimit: 10, CanSave: true}
		for _, p := range pages[layoutPhone].Panels {
			a.Panels = append(a.Panels, modulekit.LayoutPanel{ID: p.ID, Title: p.Title, Side: p.Side, Hidden: p.ID == "payment"})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a)
	}))
	defer phone.Close()
	s := New(Config{Core: phone.URL, Token: layoutModuleToken})
	data := map[string]any{"Title": "New intake call", "Context": layoutContextToken, "CSRF": testToken(t), "Input": phoneRequest{IdempotencyKey: "k", Method: "check", Format: "in_person", Others: []string{""}},
		"Methods": []string{"check", "cash"}, "Fees": consultFees{}, "Limit": 500}
	draw := func(query string) string {
		r := httptest.NewRequest(http.MethodGet, "/phone-intake?context="+layoutContextToken+query, nil)
		w := httptest.NewRecorder()
		s.renderScreen(w, r, viewer{Roles: []string{"staff"}, Token: layoutContextToken}, http.StatusOK, "phone", layoutPhone, "/phone-intake", data, true)
		return w.Body.String()
	}
	body := draw("")
	form := body[strings.Index(body, `<form method="post" action="/m/intake/api/phone-intake"`):]
	form = form[:strings.Index(form, "</form>")]
	if !strings.Contains(form, `class="layout-held"`) || !strings.Contains(form, `name="method" value="check"`) {
		t.Fatalf("a hidden section left the call form: %s", form)
	}
	if got := strings.Join(panelOrder(form), " "); got != "caller matter appointment notes payment" {
		t.Fatalf("phone panels %q", got)
	}
	if strings.Contains(form, "/m/intake/layout/") {
		t.Fatal("layout forms nested in the call form")
	}
	edit := draw("&edit=1")
	if strings.Contains(edit, `id="phone-intake"`) || !strings.Contains(edit, `id="phone-intake-arrange"`) || strings.Contains(edit, "layout-held") {
		t.Fatal("Customize on the call form should arrange panels without the call form")
	}
}
