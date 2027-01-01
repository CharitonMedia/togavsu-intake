package acceptance

import (
	"html"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Clients read the firm's own words, and the firm changes them without touching anything else.
func TestClientsReadTheFirmsWords(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	k.setSetting("public_rate_per_minute", "200")
	read := func(path string, words ...string) string {
		t.Helper()
		p := k.public("words-browser")
		page := k.want(p.browser("GET", "/p/intake/start", nil), http.StatusOK).Body
		if path != "/p/intake/start" {
			f := publicFormP2(t, page, path)
			page = k.want(p.browser("GET", f.action+"?"+f.values.Encode(), nil), http.StatusOK).Body
		}
		page = html.UnescapeString(page)
		for _, w := range words {
			if !strings.Contains(page, w) {
				t.Fatalf("%s: no %q in %s", path, w, page)
			}
		}
		return page
	}
	words := func(who string, m map[string]any, code int) {
		t.Helper()
		k.want(k.do(who, "POST", "/api/client-words", "", m), code)
	}
	// Untouched, the pages are warm and name the firm and its price.
	read("/p/intake/start", "Schedule a consultation with Example Law LLC", "We're glad you're here.", "$163, collected before we set your appointment.")
	words(coretest.Staff, map[string]any{"welcome_title": "No"}, http.StatusForbidden)
	words(coretest.Admin, map[string]any{"welcome_tag": "Serving families across Example County", "welcome_title": "Come see us at {firm}", "expect": "Say hello. We like that.\nPay {fee}. Once.", "urgent": "Is this an emergency?"}, http.StatusOK)
	read("/p/intake/start", "Serving families across Example County", "Come see us at Example Law LLC", "<strong>Say hello.</strong> We like that.", "<strong>Pay $163.</strong> Once.")
	read("/p/intake/triage", "Is this an emergency?", "An emergency consultation is $427, instead of our usual $163.", "Tell us about yourself")
	// A step about the price goes away with the price.
	k.coreFees(false, 16300, 42700)
	if page := read("/p/intake/start", "Say hello."); strings.Contains(page, "Once.") {
		t.Fatal(page)
	}
	words(coretest.Admin, map[string]any{"welcome_title": ""}, http.StatusOK)
	read("/p/intake/start", "Schedule a consultation with Example Law LLC", "Serving families across Example County")
	// A practice area reads the way the firm writes it, or isn't offered.
	area := func(m map[string]any, code int) {
		t.Helper()
		k.want(k.do(coretest.Admin, "POST", "/api/client-areas", "", m), code)
	}
	area(map[string]any{"practice_area_id": "missing"}, http.StatusUnprocessableEntity)
	area(map[string]any{"practice_area_id": k.PracticeArea, "title": "Planning ahead", "about": "Wills and more", "place": 1}, http.StatusOK)
	page := read("/p/intake/triage", "Planning ahead <small>Wills and more</small>")
	offered := strings.Count(page, `name="practice_area_id"`)
	area(map[string]any{"practice_area_id": k.PracticeArea, "hidden": true}, http.StatusOK)
	page = read("/p/intake/triage")
	if left := strings.Count(page, `name="practice_area_id"`); offered > 1 && left != offered-1 || strings.Contains(page, "Planning ahead") {
		t.Fatalf("%d of %d still offered: %s", left, offered, page)
	}
	if setup := k.want(k.do(coretest.Admin, "GET", "/settings", "", nil), http.StatusOK).Body; !strings.Contains(setup, "Serving families across Example County") || !strings.Contains(setup, "Leave it off the list") {
		t.Fatal(setup)
	}
}

// A firm that wants an address, the other party and half-hour times gets them, and what the
// visitor gives reaches the contact and the conflict check.
func TestVisitorGivesWhatTheFirmAsksFor(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	k.setSetting("public_rate_per_minute", "200")
	k.setSetting("public_address_required", "true")
	k.setSetting("times_back_to_back", "true")
	k.want(k.do(coretest.Admin, "POST", "/api/client-areas", "", map[string]any{"practice_area_id": k.PracticeArea, "other_party": true}), http.StatusOK)
	k.want(k.do(coretest.Admin, "POST", "/api/client-words", "", map[string]any{"fee_note": "Non-refundable consultation fee", "video_name": "Zoom"}), http.StatusOK)
	p := k.public("asks-browser")
	name := k.str(k.Admin.Must(200, "GET", "/api/v1/practice-areas/"+k.PracticeArea, nil), "name")
	start := k.want(p.browser("GET", "/p/intake/start?pa="+strings.ReplaceAll(strings.ToLower(name), " ", "-"), nil), http.StatusOK)
	f := publicFormP2(t, start.Body, "/p/intake/triage")
	page := k.want(p.browser("GET", f.action+"?"+f.values.Encode(), nil), http.StatusOK)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/lead")
	if f.values.Get("practice_area_id") != k.PracticeArea || f.values.Get("region") != "MO" {
		t.Fatal("the link's practice area or the firm's state was not filled in", f.values)
	}
	for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("asks"), "phone": k.phone(), "date_of_birth": "1980-02-03", "consent": "true"} {
		f.set(t, name, value)
	}
	refused := func(want string) {
		t.Helper()
		page = p.browser("POST", "", &f)
		if page.Code != http.StatusUnprocessableEntity || !strings.Contains(html.UnescapeString(page.Body), want) {
			t.Fatal(want, page.Code, page.Body)
		}
		f = publicFormP2(t, page.Body, "/p/intake/api/public/lead")
	}
	refused("Please tell us the other person's full name")
	f.set(t, "other_party_name", "Riley Madeup")
	f.set(t, "other_party_address", "200 Sample Street")
	refused("Please add your street address and ZIP code.")
	f.set(t, "street_address", "100 Sample Street")
	f.set(t, "postal_code", "65000")
	f.set(t, "date_of_birth", "2999-01-01")
	refused("Please check your date of birth")
	f.set(t, "date_of_birth", "1980-02-03")
	page = k.want(p.browser("POST", "", &f), http.StatusOK)
	lead := hiddenValue(page.Body, "lead_id")
	if !strings.Contains(page.Body, "> Zoom</label>") || !strings.Contains(page.Body, "9:30 AM") || strings.Contains(page.Body, "9:15 AM") || strings.Contains(page.Body, "9:45 AM") {
		t.Fatal("the times are not a consult apart", page.Body)
	}
	f = publicFormP2(t, page.Body, "/p/intake/api/public/book")
	page = k.want(p.browser("POST", "", &f), http.StatusOK)
	if !strings.Contains(page.Body, "Non-refundable consultation fee") {
		t.Fatal(page.Body)
	}
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	f.set(t, "payment_token", fakeCardToken(t))
	k.want(p.browser("POST", "", &f), http.StatusOK)
	contact := k.Admin.Must(200, "GET", "/api/v1/contacts/"+k.moduleString(`SELECT contact_id FROM leads WHERE id=$1`, lead), nil).Body
	if !strings.Contains(contact, "1980-02-03") {
		t.Fatal("the client's date of birth is not on the contact", contact)
	}
	records := k.Admin.Must(200, "GET", "/api/v1/conflict-records?matter_id="+k.moduleString(`SELECT matter_id FROM leads WHERE id=$1`, lead), nil).Body
	if !strings.Contains(records, "Riley Madeup") || !strings.Contains(records, "1980-02-03") {
		t.Fatal(records)
	}
}
