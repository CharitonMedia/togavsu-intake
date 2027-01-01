package acceptance

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

const savePath = "/p/intake/api/public/questionnaire/answers"

// A visitor leaves one section at a time. Each is kept, a question missed in it comes back,
// and the page's token is renewed before it runs out.
func TestPublicQuestionnaireKeepsEachSection(t *testing.T) {
	k := installedAt(t, time.Now().UTC())
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	p, lead, page := bookPublic(k, "Avery", "Sample", k.email("sections"), k.phone())
	for _, want := range []string{`data-steps="` + savePath + `"`, `data-step="about_you"`, `data-step="contact"`, `value="Avery"`, `value="Sample"`} {
		if !strings.Contains(page.Body, want) {
			t.Fatalf("%s: %s", want, page.Body)
		}
	}
	form := func(screen string) staffBrowserForm {
		f := publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
		f.action = savePath
		f.values.Set("screen", screen)
		return f
	}
	f := form("about_you")
	f.set(t, "first_name", "")
	page = p.postNoCookies(f)
	if page.Code != 422 || strings.Count(page.Body, "Please answer this question.") != 1 {
		t.Fatal(page.Code, page.Body)
	}
	f = form("about_you")
	f.set(t, "first_name", "Averykept")
	before := f.values.Get("step_token")
	page = k.want(p.postNoCookies(f), 200)
	if strings.Contains(page.Body, `class="tv-error"`) || hiddenValue(page.Body, "step_token") != before {
		t.Fatal("a saved section came back with a problem, or a fresh token was replaced")
	}
	if got := k.moduleString(`SELECT value_json FROM answers WHERE send_id=$1 AND question_id='first_name'`, lead); !strings.Contains(got, "Averykept") || sendState(k, lead) != "sent" {
		t.Fatal(got, sendState(k, lead))
	}
	// Twenty of the token's thirty minutes later, the next section brings a new one.
	*k.clock = k.clock.Add(20 * time.Minute)
	page = k.want(p.postNoCookies(form("contact")), 200)
	after := hiddenValue(page.Body, "step_token")
	if after == before || after == "" {
		t.Fatal("the token was not renewed")
	}
	*k.clock = k.clock.Add(20 * time.Minute)
	again := k.want(p.browser("GET", "/p/intake/questionnaire?"+url.Values{"lead": {lead}, "step_token": {after}}.Encode(), nil), 200)
	if !strings.Contains(again.Body, `value="Averykept"`) {
		t.Fatal(again.Body)
	}
}
