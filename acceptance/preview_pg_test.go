package acceptance

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// postNoCookies posts a rendered form the way a browser does from a page the core
// serves in a sandbox: with no cookies, so only the form's own fields carry the tokens.
func (p *pub) postNoCookies(f staffBrowserForm) coretest.Resp {
	p.k.t.Helper()
	req, err := http.NewRequest("POST", p.k.URL+f.action, strings.NewReader(f.values.Encode()))
	if err != nil {
		p.k.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", p.ua)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		p.k.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		p.k.t.Fatal(err)
	}
	return coretest.Resp{Code: res.StatusCode, Body: string(raw), Loc: res.Request.URL.RequestURI()}
}

func previewCounts(k *kit) map[string]int {
	out := map[string]int{"charges": len(k.LawPay.Charges()), "mail": len(k.Mail.Messages())}
	for _, table := range []string{"matters", "contacts", "payments", "calendar_events", "notifications", "notes", "practice_records"} {
		out[table] = k.Count(`SELECT count(*) FROM core.` + table)
	}
	for _, table := range []string{"leads", "slot_holds", "form_sends", "answers", "bookings", "card_intents", "card_attempts"} {
		out[table] = k.moduleCount(`SELECT count(*) FROM ` + table)
	}
	return out
}

// An admin walks every public page with public intake off, and nothing is left behind.
func TestPublicPreviewWalk(t *testing.T) {
	for _, mode := range []string{"fees", "no fees"} {
		t.Run(mode, func(t *testing.T) {
			k := installed(t)
			k.firm()
			k.enablePublic()
			k.setSetting("public_flow_enabled", "false")
			k.LawPay.Configure()
			k.coreFees(mode == "fees", 16300, 42700)
			p := k.public("preview-browser")
			off := k.want(p.browser("GET", "/p/intake/start", nil), 200)
			if !strings.Contains(off.Body, "We aren&#39;t booking online right now") {
				t.Fatal(off.Body)
			}
			if r := k.do(coretest.Staff, "POST", "/api/public-preview", "", map[string]any{}); r.Code != 403 {
				t.Fatal("staff started a preview", r.Code, r.Body)
			}
			home := k.want(k.do(coretest.Admin, "GET", "/home", "", nil), 200)
			if !strings.Contains(home.Body, "See what clients see") {
				t.Fatal("no preview button on Intake home")
			}
			before := previewCounts(k)
			first := k.str(k.want(k.do(coretest.Admin, "POST", "/api/public-preview", "", map[string]any{}), 200), "url")
			banner := func(page coretest.Resp) coretest.Resp {
				t.Helper()
				k.want(page, 200)
				if !strings.Contains(page.Body, `class="preview"`) {
					t.Fatal("page isn't marked as a preview", page.Body)
				}
				return page
			}
			page := banner(p.browser("GET", first, nil))
			f := publicFormP2(t, page.Body, "/p/intake/api/public/lead")
			for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("preview"), "phone": k.phone(), "practice_area_id": k.PracticeArea, "situation": "A sample question.", "track": "something_else", "consent": "true"} {
				f.set(t, name, value)
			}
			page = banner(p.postNoCookies(f))
			f = publicFormP2(t, page.Body, "/p/intake/api/public/book")
			page = banner(p.postNoCookies(f))
			if mode == "fees" {
				if !strings.Contains(page.Body, "$163.00") || strings.Contains(page.Body, `name="payment_token"`) {
					t.Fatal("preview payment page", page.Body)
				}
				page = banner(p.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/pay")))
			}
			f = publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
			if f.values.Get("email") == "" || f.values.Get("situation") == "" {
				t.Fatal("the questionnaire asks again for what the visitor already said")
			}
			f.set(t, "first_name", "Avery")
			f.set(t, "last_name", "")
			page = p.postNoCookies(f)
			if page.Code != 422 || !strings.Contains(page.Body, `value="Avery"`) {
				t.Fatal("missed question", page.Code, page.Body)
			}
			// Leaving and coming back finds the answers still there, as it does for a client.
			tried := publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
			back := banner(p.browser("GET", "/p/intake/questionnaire?"+url.Values{"lead": {tried.values.Get("lead_id")}, "step_token": {tried.values.Get("step_token")}}.Encode(), nil))
			if got := publicFormP2(t, back.Body, "/p/intake/api/public/questionnaire").values; got.Get("first_name") != "Avery" || got.Get("last_name") != "" {
				t.Fatal("the preview forgot what was typed", got)
			}
			f = publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
			for name, value := range map[string]string{"last_name": "Sample", "email": k.email("previewq"), "phone": k.phone(), "situation": "Sample.", "consent": "true"} {
				f.set(t, name, value)
			}
			page = banner(p.postNoCookies(f))
			if !strings.Contains(page.Body, "That is the whole visit") {
				t.Fatal(page.Body)
			}
			for name, n := range previewCounts(k) {
				if before[name] != n {
					t.Errorf("the preview changed %s from %d to %d", name, before[name], n)
				}
			}
			// A made-up token is not a preview.
			bad := k.want(p.browser("GET", "/p/intake/start?step_token="+url.QueryEscape("made.up"), nil), 200)
			if strings.Contains(bad.Body, `class="preview"`) {
				t.Fatal("unsigned token opened a preview")
			}
		})
	}
}

// bookPublic goes from the first page to the questionnaire as name with email and phone.
func bookPublic(k *kit, first, last, email, phone string) (*pub, string, coretest.Resp) {
	k.t.Helper()
	p := k.public("returning-browser")
	page := k.want(p.browser("GET", "/p/intake/start", nil), 200)
	f := publicFormP2(k.t, page.Body, "/p/intake/api/public/lead")
	for name, value := range map[string]string{"first_name": first, "last_name": last, "email": email, "phone": phone, "practice_area_id": k.PracticeArea, "situation": "A sample question.", "track": "something_else", "consent": "true"} {
		f.set(k.t, name, value)
	}
	page = k.want(p.browser("POST", "", &f), 200)
	lead := hiddenValue(page.Body, "lead_id")
	f = publicFormP2(k.t, page.Body, "/p/intake/api/public/book")
	page = k.want(p.browser("POST", "", &f), 200)
	f = publicFormP2(k.t, page.Body, "/p/intake/api/public/pay")
	f.set(k.t, "payment_token", fakeCardToken(k.t))
	return p, lead, k.want(p.browser("POST", "", &f), 200)
}

// Missing a required question brings the page back with every answer, and the next
// submission goes through, from a browser that sends no cookies.
func TestPublicMissedQuestionKeepsAnswers(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	p, lead, page := bookPublic(k, "Avery", "Sample", k.email("missed"), k.phone())
	f := publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
	f.set(t, "first_name", "Averykept")
	f.set(t, "last_name", "")
	page = p.postNoCookies(f)
	if page.Code != 422 || !strings.Contains(page.Body, "Please answer this question.") || !strings.Contains(page.Body, `value="Averykept"`) {
		t.Fatal("missed question", page.Code, page.Body)
	}
	// Closing the page and opening it again still shows the answers.
	again := k.want(p.browser("GET", "/p/intake/questionnaire?"+url.Values{"lead": {lead}, "step_token": {hiddenValue(page.Body, "step_token")}}.Encode(), nil), 200)
	if !strings.Contains(again.Body, `value="Averykept"`) {
		t.Fatal("answers lost on reopening", again.Body)
	}
	f = publicFormP2(t, page.Body, "/p/intake/api/public/questionnaire")
	for name, value := range map[string]string{"last_name": "Sample", "email": k.email("missedq"), "phone": k.phone(), "situation": "Sample.", "consent": "true"} {
		f.set(t, name, value)
	}
	page = k.want(p.postNoCookies(f), 200)
	if !strings.Contains(page.Body, "Your answers have been submitted.") {
		t.Fatal(page.Body)
	}
}

// A returning client's new matter goes on the contact their portal account belongs to.
func TestPublicReturningClient(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	email, phone := k.email("returning"), k.phone()
	contactOf := func(lead string) string {
		return k.moduleString(`SELECT contact_id FROM leads WHERE id=$1`, lead)
	}
	status := func(lead string) string {
		return k.moduleString(`SELECT portal_status FROM lead_portal_access WHERE lead_id=$1`, lead)
	}
	_, first, _ := bookPublic(k, "Avery", "Sample", email, phone)
	if status(first) != "created" {
		t.Fatal(status(first))
	}
	_, second, _ := bookPublic(k, "avery", "SAMPLE", strings.ToUpper(email[:1])+email[1:], k.phone())
	if contactOf(second) != contactOf(first) || status(second) != "existing" {
		t.Fatal("a returning client got a second contact", status(second))
	}
	matter := k.moduleString(`SELECT matter_id FROM leads WHERE id=$1`, second)
	party := k.Admin.Must(200, "GET", "/api/v1/matter-parties?matter_id="+matter, nil).Body
	if strings.Count(party, `"contact_id":"`) != 1 || !strings.Contains(party, contactOf(first)) || !strings.Contains(party, `"role":"client"`) {
		t.Fatal("the returning client is not on the new matter")
	}
	if phones := k.Admin.Must(200, "GET", "/api/v1/contact-phones?contact_id="+contactOf(first), nil).Body; strings.Count(phones, `"e164":`) != 1 {
		t.Fatal("an online visitor changed an existing contact")
	}
	if k.Count(`SELECT count(*) FROM core.notifications WHERE kind='intake.followup' AND title LIKE 'Returning client, matched%'`) == 0 {
		t.Fatal("staff were not told")
	}
	mails := confirmationMailsP4(k)
	if last := mails[len(mails)-1]; !strings.Contains(last, "usual email") || !strings.Contains(last, "/portal/intake/questionnaire?") {
		t.Fatal(last)
	}
	// Someone else who shares the address keeps their own contact.
	_, third, _ := bookPublic(k, "Riley", "Sample", email, k.phone())
	if k.Count(`SELECT count(*) FROM core.notifications WHERE kind='intake.followup' AND title LIKE 'Another contact%'`) == 0 {
		t.Fatal("staff were not told the email is in use")
	}
	if contactOf(third) == contactOf(first) || status(third) != "email_in_use" {
		t.Fatal("a different person was put on another client's contact", status(third))
	}
}

// A phone number the firm could not call is refused before a time is chosen or paid for.
func TestPublicRefusesUnusablePhone(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	p := k.public("phone-browser")
	p.start()
	for _, phone := range []string{"555-0142", "660-555-01234", "call me"} {
		r := p.lead(k.email("badphone"), phone, "Avery", "Sample")
		if r.Code != 422 || !strings.Contains(r.Body, "area code") {
			t.Fatal(phone, r.Code, r.Body)
		}
	}
	if k.moduleCount(`SELECT count(*) FROM leads`) != 0 {
		t.Fatal("a refused phone saved a lead")
	}
}
