package acceptance

import (
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Read the choices a browser can select. Values are core ids; labels are names.
func publicAreaChoicesP3(body string) map[string]string {
	choices := map[string]string{}
	for _, label := range regexp.MustCompile(`(?s)<label>(.*?)</label>`).FindAllStringSubmatch(body, -1) {
		for _, input := range regexp.MustCompile(`<input\b([^>]*)>`).FindAllStringSubmatch(label[1], -1) {
			attrs := staffAttributes(input[1])
			if attrs["name"] == "practice_area_id" && attrs["type"] == "radio" {
				choices[attrs["value"]] = strings.TrimSpace(html.UnescapeString(strings.Replace(label[1], input[0], "", 1)))
			}
		}
	}
	return choices
}

func (k *kit) publicLeadFormP3(p *pub) staffBrowserForm {
	k.t.Helper()
	page := k.want(p.browser("GET", "/p/intake/start", nil), http.StatusOK)
	start := publicFormP2(k.t, page.Body, "/p/intake/triage")
	page = k.want(p.browser("GET", start.action+"?"+start.values.Encode(), nil), http.StatusOK)
	form := publicFormP2(k.t, page.Body, "/p/intake/api/public/lead")
	for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("directory"), "phone": k.phone(), "situation": "A sample contract question.", "track": "something_else", "consent": "true"} {
		form.set(k.t, name, value)
	}
	return form
}

func TestPass3NoActivePracticeAreas(t *testing.T) {
	k := installed(t)
	k.enablePublic()
	areas := k.Admin.Must(http.StatusOK, "GET", "/api/v1/practice-areas?active=true", nil)
	for _, item := range areas.JSON["data"].([]any) {
		id := item.(map[string]any)["id"].(string)
		k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/practice-areas/"+id, map[string]any{"active": false})
	}
	p := k.public("pass3-no-areas")
	for _, path := range []string{"/p/intake/start", "/p/intake/triage"} {
		page := k.want(p.browser("GET", path, nil), http.StatusOK)
		if !strings.Contains(html.UnescapeString(page.Body), "We aren't booking online right now, but we'd still like to hear from you.") || len(staffForms(page.Body)) != 0 {
			t.Fatal(page.Body)
		}
	}
	for _, role := range []string{coretest.Staff, coretest.Admin} {
		page := k.want(k.do(role, "GET", "/settings", "", nil), http.StatusOK)
		if !strings.Contains(page.Body, "the firm has no active practice areas") || !strings.Contains(page.Body, "Ask an admin to activate a practice area in core.") {
			t.Fatal(page.Body)
		}
		status := k.want(k.do(role, "GET", "/api/settings/status", "", nil), http.StatusOK)
		if status.JSON["practice_areas_available"] != false || !strings.Contains(status.JSON["message"].(string), "no active practice areas") {
			t.Fatal(status.Body)
		}
	}
	if k.moduleCount(`SELECT count(*) FROM leads`) != 0 {
		t.Fatal("unavailable public page wrote a lead")
	}
	// A core activation takes effect on the next page; no module copy is kept.
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/practice-areas/"+k.PracticeArea, map[string]any{"active": true})
	k.publicLeadFormP3(p)
	status := k.want(k.do(coretest.Staff, "GET", "/api/settings/status", "", nil), http.StatusOK)
	if status.JSON["practice_areas_available"] != true {
		t.Fatal(status.Body)
	}
}

func TestPass3InactivePracticeAreaRefused(t *testing.T) {
	k := installed(t)
	k.enablePublic()
	other := k.id(k.Admin.Must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Sample contracts", "stages": []string{"Intake"}}))
	p := k.public("pass3-stale-area")
	form := k.publicLeadFormP3(p)
	form.set(t, "practice_area_id", other)
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/practice-areas/"+other, map[string]any{"active": false})
	beforeM, beforeP := k.matters(), k.payments()
	page := k.want(p.browser("POST", "", &form), http.StatusUnprocessableEntity)
	if !strings.Contains(html.UnescapeString(page.Body), "We can't take that one online right now. Please choose another, or call us.") || !strings.Contains(page.Body, form.values.Get("email")) {
		t.Fatal(page.Body)
	}
	choices := publicAreaChoicesP3(page.Body)
	if _, found := choices[other]; found || len(choices) == 0 {
		t.Fatalf("inactive area was offered: %v", choices)
	}
	if k.moduleCount(`SELECT count(*) FROM leads`) != 0 || k.matters() != beforeM || k.payments() != beforeP {
		t.Fatal("inactive area wrote a lead, matter or payment")
	}
	// Correct the stale choice using the re-rendered form and its current tokens.
	form = publicFormP2(t, page.Body, "/p/intake/api/public/lead")
	for id := range choices {
		form.set(t, "practice_area_id", id)
		break
	}
	k.want(p.browser("POST", "", &form), http.StatusOK)
	if k.moduleCount(`SELECT count(*) FROM leads WHERE practice_area_id=$1`, form.values.Get("practice_area_id")) != 1 {
		t.Fatal("corrected form did not save the selected core area")
	}
}
