package acceptance

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

var anotherVisitLink = regexp.MustCompile(`href="(/p/intake/start\?again=[^"]+)" target="_top"`)

func nextAddress(t *testing.T, r coretest.Resp) string {
	t.Helper()
	var out struct {
		Next string `json:"next"`
	}
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil || out.Next == "" {
		t.Fatal("no next address", r.Code, r.Body, err)
	}
	return out.Next
}

// A client in the portal books another visit with their details filled in, and the new
// matter goes on the contact they already have.
func TestClientBooksAnotherVisit(t *testing.T) {
	k := installed(t)
	k.firm()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/contacts/"+k.ClientContact, map[string]any{"given_name": "Avery", "family_name": "Sample"})
	phone := k.phone()
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{"contact_id": k.ClientContact, "label": "Cell", "primary": true, "e164": phone})
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-addresses", map[string]any{"contact_id": k.ClientContact, "label": "home", "primary": true, "line1": "1 Sample Street", "city": "Sampletown", "region": "MO", "postal_code": "00001"})
	if page := browserGet(t, k, coretest.ClientRole, "/client/questionnaire", ""); strings.Contains(page, "/p/intake/start") {
		t.Fatal("offers to book online while that is off")
	}
	k.enablePublic()
	found := anotherVisitLink.FindStringSubmatch(browserGet(t, k, coretest.ClientRole, "/client/questionnaire", ""))
	if found == nil {
		t.Fatal("no link to book another visit")
	}
	link := html.UnescapeString(found[1])
	if strings.Contains(link, "Avery") || strings.Contains(link, "@") {
		t.Fatal("the address says who it's for", link)
	}
	p := k.public("another-browser")
	page := k.want(p.browser("GET", link, nil), 200)
	f := publicFormP2(t, page.Body, "/p/intake/api/public/lead")
	for name, want := range map[string]string{"first_name": "Avery", "last_name": "Sample", "street_address": "1 Sample Street", "city": "Sampletown", "postal_code": "00001"} {
		if got := f.values.Get(name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	if f.values.Get("email") == "" || f.values.Get("phone") == "" || !strings.Contains(page.Body, "Welcome back.") {
		t.Fatal("asks again for what the firm has", f.values)
	}
	// Another email still puts the matter on the contact they signed in with.
	f.set(t, "email", k.email("another"))
	f.set(t, "practice_area_id", k.PracticeArea)
	f.set(t, "situation", "Another sample question.")
	f.set(t, "consent", "true")
	page = k.want(p.postNoCookies(f), 200)
	lead := hiddenValue(page.Body, "lead_id")
	page = k.want(p.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/book")), 200)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	f.set(t, "payment_token", fakeCardToken(t))
	f.values.Set("answer", "next")
	done := k.want(p.postNoCookies(f), 200)
	matter := k.moduleString(`SELECT matter_id FROM leads WHERE id=$1`, lead)
	if got := nextAddress(t, done); got != "/portal/intake/questionnaire?matter_id="+matter {
		t.Fatal("they aren't sent back to the portal", got)
	}
	if k.moduleString(`SELECT contact_id FROM leads WHERE id=$1`, lead) != k.ClientContact || k.moduleString(`SELECT portal_status FROM lead_portal_access WHERE lead_id=$1`, lead) != "existing" {
		t.Fatal("the new matter isn't on the client's contact")
	}
	if k.moduleCount(`SELECT count(*) FROM form_sends WHERE matter_id=$1 AND contact_id=$2`, matter, k.ClientContact) != 1 {
		t.Fatal("their questions aren't waiting in the portal")
	}

	// A note someone changed is nobody's, and booking for someone else makes a contact.
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	note := u.Query().Get("again")
	stranger := k.public("stranger-browser")
	for _, bad := range []string{note[:len(note)-2] + "xx", "x" + note, strings.SplitN(note, ".", 2)[0], "."} {
		page = k.want(stranger.browser("GET", "/p/intake/start?"+url.Values{"again": {bad}}.Encode(), nil), 200)
		if got := publicFormP2(t, page.Body, "/p/intake/api/public/lead").values; got.Get("last_name") != "" || got.Get("email") != "" {
			t.Fatal("a changed note filled the page", got)
		}
	}
	page = k.want(p.browser("GET", link, nil), 200)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/lead")
	for name, value := range map[string]string{"first_name": "Morgan", "email": k.email("someone"), "practice_area_id": k.PracticeArea, "situation": "A sample question.", "consent": "true"} {
		f.set(t, name, value)
	}
	page = k.want(p.postNoCookies(f), 200)
	lead = hiddenValue(page.Body, "lead_id")
	page = k.want(p.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/book")), 200)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	f.set(t, "payment_token", fakeCardToken(t))
	k.want(p.postNoCookies(f), 200)
	if k.moduleString(`SELECT contact_id FROM leads WHERE id=$1`, lead) == k.ClientContact {
		t.Fatal("someone else's matter went on this client")
	}
}
