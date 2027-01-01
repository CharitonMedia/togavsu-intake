package acceptance

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// A visitor says what they need before the questions, and answers the firm's form for it,
// or one form for everything they ticked.
func TestOnlineChoicesPickTheForm(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	k.setSetting("public_rate_per_minute", "200")
	own := func(id, title, question string) string {
		return k.str(k.wantOne(k.do(coretest.Admin, "POST", "/api/forms", "", map[string]any{"title": title, "definition": map[string]any{"id": id, "tracks": []any{map[string]any{"id": id, "title": title, "screens": []any{
			map[string]any{"id": "shared", "title": "You", "fields": []any{map[string]any{"id": "client.full_name", "type": "text", "label": "Full name"}}},
			map[string]any{"id": id + "-1", "title": title, "fields": []any{map[string]any{"id": id + "-detail", "type": "text", "label": question}}},
		}}}}}), http.StatusOK, http.StatusCreated), "id")
	}
	llc, charity := own("llc", "Sample LLC questionnaire", "What will the LLC do?"), own("charity", "Sample charity questionnaire", "Whom will it help?")
	save := func(who, area string, code int, choices ...any) {
		t.Helper()
		k.want(k.do(who, "POST", "/api/online-choices", "", map[string]any{"practice_area_id": area, "choices": choices}), code)
	}
	choice := func(label, form string) any {
		return map[string]any{"label": label, "about": "More words", "form_id": form}
	}
	save(coretest.Staff, k.PracticeArea, http.StatusForbidden, choice("An LLC", llc))
	save(coretest.Admin, k.PracticeArea, http.StatusUnprocessableEntity, choice("An LLC", "missing"))
	save(coretest.Admin, k.PracticeArea, http.StatusOK, choice("An LLC", llc), choice("A charity", charity), choice("Not sure yet", llc))
	if page := k.want(k.do(coretest.Admin, "GET", "/forms", "", nil), http.StatusOK); !strings.Contains(page.Body, "An LLC, A charity, Not sure yet") {
		t.Fatal(page.Body)
	}
	start := func(tag string) (*pub, string, staffBrowserForm, string) {
		t.Helper()
		p, lead, page := bookPublic(k, "Avery", "Sample", k.email(tag), k.phone())
		if !strings.Contains(page.Body, "Before we begin") || strings.Contains(page.Body, "What will the LLC do?") {
			t.Fatal(page.Body)
		}
		return p, lead, publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire/choice"), page.Body
	}
	value := func(body, label string) string {
		t.Helper()
		before, _, ok := strings.Cut(body, `"> `+label+` <small>`)
		if !ok {
			t.Fatal(label, body)
		}
		return before[strings.LastIndex(before, `"`)+1:]
	}

	p, lead, f, body := start("one-choice")
	f.values.Del("choice")
	page := p.browser("POST", "", &f)
	if page.Code != http.StatusUnprocessableEntity || !strings.Contains(page.Body, "Please choose at least one.") || !strings.Contains(page.Body, "A charity") {
		t.Fatal(page.Code, page.Body)
	}
	f = publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire/choice")
	f.values["choice"] = []string{value(body, "A charity")}
	page = k.want(p.browser("POST", "", &f), http.StatusOK)
	if !strings.Contains(page.Body, "Whom will it help?") || strings.Contains(page.Body, "What will the LLC do?") || !strings.Contains(page.Body, `value="Avery Sample"`) {
		t.Fatal(page.Body)
	}
	// An answer kept between parts, with no page drawn and nothing required.
	q := publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
	q.set(t, "charity-detail", "Kept as typed")
	q.values.Set("at_screen", "charity-1")
	q.values.Del("_return")
	q.action = savePath
	next := answered(t, k.want(p.postNoCookies(q), http.StatusOK))["step_token"]
	again := k.want(p.browser("GET", "/p/intake/questionnaire?"+url.Values{"lead": {lead}, "step_token": {next}}.Encode(), nil), http.StatusOK)
	if !strings.Contains(again.Body, `value="Kept as typed"`) || !strings.Contains(again.Body, `data-at="charity-1"`) {
		t.Fatal(again.Body)
	}

	p, lead, f, body = start("two-choices")
	// The same pick waits in the portal for a client who stops here.
	if state := sendState(k, lead); state != "sent" {
		t.Fatal(state)
	}
	f.values["choice"] = []string{value(body, "An LLC"), value(body, "A charity"), value(body, "Not sure yet")}
	page = k.want(p.browser("POST", "", &f), http.StatusOK)
	if strings.Count(page.Body, `name="client.full_name"`) != 1 || !strings.Contains(page.Body, "What will the LLC do?") || !strings.Contains(page.Body, "Whom will it help?") {
		t.Fatal(page.Body)
	}
	title := k.moduleString(`SELECT f.title FROM form_sends s JOIN form_versions v ON v.id=s.form_version_id JOIN forms f ON f.id=v.form_id WHERE s.id=$1`, lead)
	if title != "Sample LLC and Sample charity questionnaire" {
		t.Fatal(title)
	}

	// Someone whose kind of help has no choices picks from all of them.
	save(coretest.Admin, k.PracticeArea, http.StatusOK)
	_, _, page = bookPublic(k, "Avery", "Sample", k.email("no-choices"), k.phone())
	if strings.Contains(page.Body, "Before we begin") || !strings.Contains(page.Body, "What happened, in your own words") {
		t.Fatal(page.Body)
	}
}

// Changing a detail before paying corrects the lead instead of adding one.
func TestVisitCorrectsItsLead(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	p := k.public("one-page")
	page := k.want(p.browser("GET", "/p/intake/start", nil), http.StatusOK)
	for _, want := range []string{`id="visit"`, `id="public-about"`, `data-tier="standard"`, `data-tier="emergency"`} {
		if !strings.Contains(page.Body, want) {
			t.Fatal(want, page.Body)
		}
	}
	f := publicFormP2(t, page.Body, "/p/intake/api/public/lead")
	for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("corrects"), "phone": k.phone(), "practice_area_id": k.PracticeArea, "consent": "true"} {
		f.set(t, name, value)
	}
	f.values.Del("_return")
	first := answered(t, k.want(p.postNoCookies(f), http.StatusCreated))
	lead := first["lead_id"]
	f.set(t, "first_name", "Aubrey")
	f.values.Set("lead_id", lead)
	if code := p.postNoCookies(f).Code; code != http.StatusUnauthorized {
		t.Fatal("another visit's token corrected the lead", code)
	}
	f.values.Set("step_token", first["step_token"])
	f.values.Set("module_csrf", first["csrf"])
	second := answered(t, k.want(p.postNoCookies(f), http.StatusCreated))
	if second["lead_id"] != lead || !strings.Contains(k.moduleString(`SELECT payload_json FROM leads WHERE id=$1`, lead), `"first":"Aubrey"`) {
		t.Fatal(second)
	}
	if n := k.moduleString(`SELECT count(*)::text FROM leads`); n != "1" {
		t.Fatal(n)
	}
}

// answered reads a browser script's answer, leaving out what isn't text.
func answered(t *testing.T, r coretest.Resp) map[string]string {
	t.Helper()
	var all map[string]any
	if err := json.Unmarshal([]byte(r.Body), &all); err != nil {
		t.Fatal(err, r.Body)
	}
	out := map[string]string{}
	for key, value := range all {
		out[key], _ = value.(string)
	}
	return out
}
