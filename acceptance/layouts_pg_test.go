package acceptance

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

var layoutPanelRE = regexp.MustCompile(`data-panel="([a-z-]+)"`)

func layoutOrder(body string) string {
	var out []string
	for _, m := range layoutPanelRE.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, " ")
}

// Every Intake staff screen is arranged per person through the core: staff arrange
// it like anyone else, one person's arrangement leaves another's alone, and agents
// read and write it with the core's layout endpoints.
func TestLayoutsStaffArrangeIntakeScreens(t *testing.T) {
	k := installed(t)
	k.firm()

	pages := k.want(k.Staff.Do(http.MethodGet, "/api/v1/layout-pages", nil), http.StatusOK).Body
	for _, id := range []string{"home", "lead", "phone", "call", "questionnaires", "forms", "form", "answers", "settings"} {
		if !strings.Contains(pages, `"m.intake.`+id+`"`) {
			t.Fatalf("layout pages lack m.intake.%s: %s", id, pages)
		}
	}

	home := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK).Body
	if got := layoutOrder(home); got != "start unfinished reviews leads submitted flagged" {
		t.Fatalf("home panels %q", got)
	}
	if !strings.Contains(home, `id="page-setups"`) || !strings.Contains(home, "Customize") {
		t.Fatalf("home lacks the setup bar: %s", home)
	}
	edit := k.want(k.do(coretest.Staff, "GET", "/home?edit=1", "", nil), http.StatusOK).Body
	if !strings.Contains(edit, `action="/m/intake/layout/panel"`) {
		t.Fatalf("Customize lacks panel buttons: %s", edit)
	}

	// Staff move Start a call below Calls and leads with the Customize form.
	moved := k.do(coretest.Staff, "POST", "/layout/panel", "", url.Values{"context": {k.ctx(coretest.Staff, "")}, "page": {"home"},
		"back": {"/m/intake/home"}, "edit": {"1"}, "panel": {"start"}, "op": {"down"}, "past": {"leads"}})
	if moved.Code != http.StatusSeeOther && moved.Code != http.StatusOK {
		t.Fatalf("panel move answered %d: %s", moved.Code, moved.Body)
	}
	if strings.Contains(moved.Body, "couldn") {
		t.Fatalf("panel move refused: %s", moved.Body)
	}
	if got := layoutOrder(k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK).Body); got != "leads unfinished reviews start submitted flagged" {
		t.Fatalf("staff home after the move %q", got)
	}
	if got := layoutOrder(k.want(k.do(coretest.Attorney, "GET", "/home", "", nil), http.StatusOK).Body); got != "start unfinished reviews leads submitted flagged" {
		t.Fatalf("attorney home changed with the staff move %q", got)
	}
	var me struct {
		Widgets []struct {
			ID string `json:"widget_id"`
			Y  int    `json:"y"`
		} `json:"widgets"`
	}
	k.decode(k.want(k.Staff.Do(http.MethodGet, "/api/v1/me/layout?page=m.intake.home", nil), http.StatusOK), &me)
	rows := map[string]int{}
	for _, w := range me.Widgets {
		rows[w.ID] = w.Y
	}
	if len(rows) != len(strings.Fields("start unfinished reviews leads submitted flagged")) || rows["leads"] >= rows["start"] {
		t.Fatalf("agent layout read disagrees with the screen: %+v", me)
	}

	// Hiding a phone intake section keeps its fields in the call form.
	k.wantOne(k.do(coretest.Staff, "POST", "/layout/panel", "", url.Values{"context": {k.ctx(coretest.Staff, "")}, "page": {"phone"},
		"back": {"/m/intake/phone-intake"}, "panel": {"payment"}, "op": {"hide"}}), http.StatusSeeOther, http.StatusOK)
	phone := k.want(k.do(coretest.Staff, "GET", "/phone-intake", "", nil), http.StatusOK).Body
	form := phone[strings.Index(phone, `id="phone-intake"`):]
	form = form[:strings.Index(form, "</form>")]
	if !strings.Contains(form, `class="layout-held"`) || !strings.Contains(form, `name="method"`) {
		t.Fatalf("hidden payment section left the call form: %s", form)
	}
	if got := layoutOrder(form); got != "caller matter appointment notes payment" {
		t.Fatalf("phone panels %q", got)
	}
}

// layoutAnswer is the arrangement Intake's layout endpoints answer.
type layoutAnswer struct {
	Panels []struct {
		ID     string `json:"id"`
		Hidden bool   `json:"hidden"`
	} `json:"panels"`
	Setups []struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Default bool   `json:"default"`
	} `json:"setups"`
	Options []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"reset_options"`
	Current    string `json:"current"`
	SetupLimit int    `json:"setup_limit"`
	CanSave    bool   `json:"can_save"`
}

// shown lists the shown panels in order, and hidden ones after a "|".
func (a layoutAnswer) shown() string {
	var on, off []string
	for _, p := range a.Panels {
		if p.Hidden {
			off = append(off, p.ID)
		} else {
			on = append(on, p.ID)
		}
	}
	return strings.Join(on, " ") + "|" + strings.Join(off, " ")
}

// AC-010 through Intake's agent endpoints on a real core: a named default, Reset back to
// it exactly, the Reset order, a role's starting layout, the saved-setup limit, a
// repeated write with the same Idempotency-Key, and the refusals.
func TestLayoutsAgentEndpointsRoundTrip(t *testing.T) {
	k := installed(t)
	k.firm()
	call := func(who, method, path string, body any, code int, hdr ...string) layoutAnswer {
		t.Helper()
		r := k.want(k.do(who, method, "/api/layouts/home"+path, "", body, hdr...), code)
		var a layoutAnswer
		if code == http.StatusOK {
			k.decode(r, &a)
		}
		return a
	}
	standard := "start unfinished reviews leads submitted flagged|"
	if got := call(coretest.Staff, "GET", "", nil, http.StatusOK).shown(); got != standard {
		t.Fatalf("staff home starts %q", got)
	}

	// A named default: Calls and leads first, Flagged hidden.
	call(coretest.Staff, "POST", "/panels/start/down", map[string]any{"past": "leads"}, http.StatusOK)
	call(coretest.Staff, "POST", "/panels/flagged/hide", nil, http.StatusOK)
	saved := call(coretest.Staff, "POST", "/setups", map[string]any{"name": "Calls first", "default": true}, http.StatusOK)
	want := "leads unfinished reviews start submitted|flagged"
	if saved.shown() != want || saved.Current != "Calls first" || len(saved.Setups) != 1 || !saved.Setups[0].Default {
		t.Fatalf("saved default %+v", saved)
	}
	def := saved.Setups[0].ID
	// A same-named setup is refused as a conflict.
	call(coretest.Staff, "POST", "/setups", map[string]any{"name": "Calls first"}, http.StatusConflict)

	// Change the screen, then Reset with no choice: the default comes back exactly.
	call(coretest.Staff, "POST", "/panels/flagged/show", nil, http.StatusOK)
	changed := call(coretest.Staff, "POST", "/panels/submitted/up", map[string]any{"past": "start"}, http.StatusOK)
	if changed.Current != "" || changed.shown() == want {
		t.Fatalf("change did not leave the saved setup: %+v", changed)
	}
	if got := call(coretest.Staff, "POST", "/reset", map[string]any{}, http.StatusOK); got.shown() != want || got.Current != "Calls first" {
		t.Fatalf("reset to the default %+v", got)
	}

	// Reset choices: the default first, other setups, then the standard layout.
	call(coretest.Staff, "POST", "/panels/leads/hide", nil, http.StatusOK)
	plain := call(coretest.Staff, "POST", "/setups", map[string]any{"name": "No leads"}, http.StatusOK)
	if n := len(plain.Options); n != 3 || plain.Options[0].ID != def || plain.Options[1].Name != "No leads" || plain.Options[2].ID != string(modulekit.LayoutStandard) {
		t.Fatalf("reset choices %+v", plain.Options)
	}
	if got := call(coretest.Staff, "POST", "/reset", map[string]any{"setup_id": string(modulekit.LayoutStandard)}, http.StatusOK); got.shown() != standard {
		t.Fatalf("reset to the standard layout %q", got.shown())
	}

	// The same Idempotency-Key moves the panel once.
	key := k.str(k.want(k.Staff.Do(http.MethodGet, "/api/v1/me", nil), http.StatusOK), "id") + "-layout-retry"
	first := call(coretest.Staff, "POST", "/panels/start/down", map[string]any{"past": "leads"}, http.StatusOK, "Idempotency-Key", key)
	again := call(coretest.Staff, "POST", "/panels/start/down", map[string]any{"past": "leads"}, http.StatusOK, "Idempotency-Key", key)
	if first.shown() != "leads unfinished reviews start submitted flagged|" || again.shown() != first.shown() {
		t.Fatalf("retry with the same key moved again: %q then %q", first.shown(), again.shown())
	}
	call(coretest.Staff, "POST", "/panels/start/down", map[string]any{"past": "submitted"}, http.StatusConflict, "Idempotency-Key", key)

	// Rename and delete through the endpoints.
	renamed := call(coretest.Staff, "POST", "/setups/"+plain.Setups[1].ID+"/rename", map[string]any{"name": "Quiet"}, http.StatusOK)
	if renamed.Setups[1].Name != "Quiet" {
		t.Fatalf("rename %+v", renamed.Setups)
	}
	if got := call(coretest.Staff, "DELETE", "/setups/"+plain.Setups[1].ID, nil, http.StatusOK); len(got.Setups) != 1 {
		t.Fatalf("delete left %+v", got.Setups)
	}

	// The saved-setup limit: once full, saving answers layout_limit.
	limit := call(coretest.Staff, "GET", "", nil, http.StatusOK)
	for i := len(limit.Setups); i < limit.SetupLimit; i++ {
		call(coretest.Staff, "POST", "/setups", map[string]any{"name": "Setup " + strconv.Itoa(i)}, http.StatusOK)
	}
	full := call(coretest.Staff, "GET", "", nil, http.StatusOK)
	if full.CanSave || len(full.Setups) != limit.SetupLimit {
		t.Fatalf("full setups %d of %d, can_save %v", len(full.Setups), limit.SetupLimit, full.CanSave)
	}
	r := k.want(k.do(coretest.Staff, "POST", "/api/layouts/home/setups", "", map[string]any{"name": "One more"}), http.StatusConflict)
	if r.JSON["code"] != "layout_limit" {
		t.Fatalf("full setups answered %s", r.Body)
	}

	// A role's starting layout: staff may not set one; an admin's arrangement becomes
	// the layout an attorney starts from.
	call(coretest.Staff, "POST", "/role-layout", map[string]any{"role": "attorney"}, http.StatusForbidden)
	call(coretest.Admin, "POST", "/panels/submitted/hide", nil, http.StatusOK)
	call(coretest.Admin, "POST", "/role-layout", map[string]any{"role": "attorney"}, http.StatusOK)
	if got := call(coretest.Attorney, "GET", "", nil, http.StatusOK).shown(); got != "start unfinished reviews leads flagged|submitted" {
		t.Fatalf("attorney starts from %q", got)
	}
	if got := layoutOrder(k.want(k.do(coretest.Attorney, "GET", "/home", "", nil), http.StatusOK).Body); got != "start unfinished reviews leads flagged" {
		t.Fatalf("attorney home draws %q", got)
	}

	// Refusals: an undeclared page, an unknown panel change, and a panel the page lacks.
	k.want(k.do(coretest.Staff, "GET", "/api/layouts/nope", "", nil), http.StatusNotFound)
	k.want(k.do(coretest.Staff, "POST", "/api/layouts/home/panels/start/spin", "", nil), http.StatusNotFound)
	call(coretest.Staff, "POST", "/panels/nope/hide", nil, http.StatusUnprocessableEntity)
}
