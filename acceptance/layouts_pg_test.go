package acceptance

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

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
	if got := layoutOrder(home); got != "start leads submitted flagged" {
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
	if got := layoutOrder(k.want(k.do(coretest.Staff, "GET", "/home", "", nil), http.StatusOK).Body); got != "leads start submitted flagged" {
		t.Fatalf("staff home after the move %q", got)
	}
	if got := layoutOrder(k.want(k.do(coretest.Attorney, "GET", "/home", "", nil), http.StatusOK).Body); got != "start leads submitted flagged" {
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
	if len(rows) != len(strings.Fields("start leads submitted flagged")) || rows["leads"] >= rows["start"] {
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
