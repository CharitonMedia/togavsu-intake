package acceptance

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func (k *kit) reviewArea() string {
	k.t.Helper()
	form := k.str(k.wantOne(k.do(coretest.Admin, "POST", "/api/forms", "", map[string]any{"title": "Sample case form", "definition": map[string]any{"tracks": []any{map[string]any{"id": "main", "title": "Main", "screens": []any{
		map[string]any{"id": "who", "title": "About you", "fields": []any{
			map[string]any{"id": "full_name", "type": "text", "label": "Full name", "required": true},
			map[string]any{"id": "number", "type": "masked", "label": "Sample number"}}},
		map[string]any{"id": "case", "title": "Your case", "fields": []any{map[string]any{"id": "detail", "type": "text", "label": "What was decided?", "required": true}}},
	}}}}}), http.StatusOK, http.StatusCreated), "id")
	k.want(k.do(coretest.Staff, "POST", "/api/review-areas", "", map[string]any{"practice_area_id": k.PracticeArea, "form_id": form}), http.StatusForbidden)
	k.want(k.do(coretest.Admin, "POST", "/api/review-areas", "", map[string]any{"practice_area_id": k.PracticeArea, "form_id": "missing"}), http.StatusUnprocessableEntity)
	k.want(k.do(coretest.Admin, "POST", "/api/review-areas", "", map[string]any{"practice_area_id": k.PracticeArea, "form_id": form, "intro": "Sample words above the form.", "received": "Sample words after."}), http.StatusOK)
	return form
}

// sendCase walks a visitor to the end of their case and answers the lead and its token.
func sendCase(k *kit, first, email string) (*pub, string, string) {
	k.t.Helper()
	p := k.public("case-browser")
	page := k.want(p.browser("GET", "/p/intake/start", nil), 200)
	if !strings.Contains(page.Body, "data-read-first") {
		k.t.Fatal("the first page doesn't know this help is read first")
	}
	f := publicFormP2(k.t, page.Body, "/p/intake/api/public/lead")
	for name, value := range map[string]string{"first_name": first, "last_name": "Sample", "email": email, "phone": k.phone(), "practice_area_id": k.PracticeArea, "situation": "A sample question.", "track": "something_else", "consent": "true", "emergency": "true"} {
		f.set(k.t, name, value)
	}
	page = k.want(p.postNoCookies(f), 200)
	if !strings.Contains(page.Body, "Sample words above the form.") || strings.Contains(page.Body, "Pick a time") {
		k.t.Fatal("the visitor wasn't asked about their case", page.Body)
	}
	f = publicFormP2(k.t, page.Body, "/p/intake/api/public/case")
	if f.values.Get("full_name") != first+" Sample" {
		k.t.Fatal("asks again for the name", f.values)
	}
	lead := f.values.Get("lead_id")
	f.set(k.t, "number", "123-45-6789")
	missed := p.postNoCookies(f)
	if missed.Code != 422 || !strings.Contains(missed.Body, "Please answer this question.") {
		k.t.Fatal("missed question", missed.Code, missed.Body)
	}
	// Booking isn't open to someone whose case the firm hasn't read.
	page = k.want(p.browser("GET", "/p/intake/booking?"+url.Values{"lead": {lead}, "step_token": {f.values.Get("step_token")}}.Encode(), nil), 200)
	f = publicFormP2(k.t, page.Body, "/p/intake/api/public/case")
	f.set(k.t, "detail", "A sample decision")
	page = k.want(p.postNoCookies(f), 200)
	if !strings.Contains(page.Body, "Sample words after.") || strings.Contains(page.Body, "<form") {
		k.t.Fatal("the case wasn't sent", page.Body)
	}
	if again := p.postNoCookies(f); again.Code != http.StatusConflict {
		k.t.Fatal("a case was sent twice", again.Code)
	}
	return p, lead, f.values.Get("step_token")
}

var mailedLink = regexp.MustCompile(`https://[^/\s]+(/p/intake/schedule\?code=\S+)`)

// The firm reads the case, accepts it, and the person books a free time from the email.
func TestCaseReviewAccepted(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	k.setSetting("public_rate_per_minute", "200")
	k.reviewArea()
	email := k.email("case")
	matters := k.matters()
	p, lead, token := sendCase(k, "Avery", email)
	if k.matters() != matters || k.moduleCount(`SELECT count(*) FROM leads WHERE id=$1 AND contact_id IS NULL AND step_reached='reviewing'`, lead) != 1 {
		t.Fatal("a case nobody read opened a matter or a contact")
	}
	if raw := k.moduleString(`SELECT answers_json FROM case_reviews WHERE lead_id=$1`, lead); strings.Contains(raw, "6789") || !strings.Contains(raw, "A sample decision") {
		t.Fatal("the saved case", raw)
	}
	home := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), 200)
	if !strings.Contains(home.Body, `data-review="`+lead+`"`) {
		t.Fatal("the case isn't on Intake home", home.Body)
	}
	page := k.want(k.do(coretest.Staff, "GET", "/review?lead="+lead, "", nil), 200)
	for _, want := range []string{"Avery Sample", email, "A sample decision", "***-**-6789", "Accept and send the link"} {
		if !strings.Contains(page.Body, want) {
			t.Fatalf("%s isn't on the case: %s", want, page.Body)
		}
	}
	// A name the firm already knows stops the first press.
	k.conflict("Avery Sample")
	sent := len(k.Mail.Messages())
	held := k.want(k.do(coretest.Staff, "POST", "/api/case-reviews/"+lead+"/accept", "", map[string]any{}), 200)
	if !strings.Contains(held.Body, `"sent":false`) || !strings.Contains(held.Body, `"state":"waiting"`) || len(k.Mail.Messages()) != sent {
		t.Fatal("a possible conflict didn't stop the email", held.Body)
	}
	done := k.want(k.do(coretest.Staff, "POST", "/api/case-reviews/"+lead+"/accept", "", map[string]any{"conflicts_checked": true}), 200)
	if !strings.Contains(done.Body, `"sent":true`) || k.matters() != matters+1 {
		t.Fatal("accepting", done.Body, k.matters()-matters)
	}
	matter := k.str(done, "matter_id")
	if k.moduleCount(`SELECT count(*) FROM form_sends WHERE matter_id=$1 AND state='submitted'`, matter) != 1 {
		t.Fatal("the case isn't on the matter")
	}
	mail := k.Mail.Messages()
	// Their sign-in details and the link.
	if len(mail) != sent+2 || k.moduleCount(`SELECT count(*) FROM lead_portal_access WHERE lead_id=$1 AND portal_status='created'`, lead) != 1 {
		t.Fatal("emails", len(mail)-sent)
	}
	found := mailedLink.FindStringSubmatch(mail[len(mail)-1].Data)
	if found == nil {
		t.Fatal("no link in the email", mail[len(mail)-1].Data)
	}
	// The old page can't book, a wrong code finds nothing, and opening the link is harmless.
	old := p.browser("GET", "/p/intake/booking?"+url.Values{"lead": {lead}, "step_token": {token}}.Encode(), nil)
	if old.Code == 200 && !strings.Contains(old.Body, "Pick a time") {
		t.Fatal(old.Code, old.Body)
	}
	visitor := k.public("link-browser")
	page = k.want(visitor.browser("GET", found[1]+"wrong", nil), 200)
	if r := visitor.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/schedule")); r.Code != 404 {
		t.Fatal("a made-up code opened a case", r.Code, r.Body)
	}
	page = k.want(visitor.browser("GET", found[1], nil), 200)
	page = k.want(visitor.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/schedule")), 200)
	if strings.Contains(page.Body, "Payment") {
		t.Fatal("a free consultation shows a payment step", page.Body)
	}
	if k.coreSays("choose_password_until") {
		// Booking ends where they choose their own password, and from there in the portal.
		f := publicFormP2(t, page.Body, "/p/intake/api/public/book")
		f.values.Set("answer", "next")
		to := nextAddress(t, k.want(visitor.postNoCookies(f), 200))
		if !strings.HasPrefix(to, "/choose-password?token=") || !strings.Contains(to, "&color=9b5530&") || !strings.Contains(to, url.QueryEscape("/portal/intake/questionnaire?matter_id="+matter)) {
			t.Fatal("no page to choose a password", to)
		}
		if chosen := k.want(visitor.browser("GET", to, nil), 200); !strings.Contains(chosen.Body, "Choose a password") {
			t.Fatal(chosen.Body)
		}
		// The emailed link still opens their questions on the website.
		page = k.want(visitor.browser("GET", found[1], nil), 200)
		page = k.want(visitor.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/schedule")), 200)
	} else {
		page = k.want(visitor.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/book")), 200)
	}
	if !strings.Contains(page.Body, "Your consultation is free.") || !strings.Contains(page.Body, "/p/intake/api/public/questionnaire") {
		t.Fatal("booking", page.Body)
	}
	if k.matters() != matters+1 || len(k.LawPay.Charges()) != 0 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1 AND matter_id=$2`, lead, matter) != 1 {
		t.Fatal("the booking made another matter, or a charge", k.matters()-matters, len(k.LawPay.Charges()))
	}
	if r := k.do(coretest.Staff, "POST", "/api/case-reviews/"+lead+"/accept", "", map[string]any{}); r.Code != http.StatusConflict {
		t.Fatal("a new link for someone who booked", r.Code, r.Body)
	}

	// With room for one free consultation a week, the next person isn't offered that week.
	k.setSetting("free_consults_per_week", "1")
	taken, err := time.Parse(time.DateOnly, k.moduleString(`SELECT to_char(starts_at AT TIME ZONE 'America/Chicago','YYYY-MM-DD') FROM bookings WHERE lead_id=$1`, lead))
	if err != nil {
		t.Fatal(err)
	}
	_, second, _ := sendCase(k, "Morgan", k.email("secondcase"))
	accepted := k.want(k.do(coretest.Staff, "POST", "/api/case-reviews/"+second+"/accept", "", map[string]any{}), 200)
	next := k.public("second-browser")
	page = k.want(next.browser("GET", mailedLink.FindStringSubmatch(k.str(accepted, "link"))[1], nil), 200)
	page = k.want(next.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/schedule")), 200)
	days := regexp.MustCompile(`[?&;]day=(\d{4}-\d\d-\d\d)`).FindAllStringSubmatch(page.Body, -1)
	if len(days) == 0 {
		t.Fatal("no days left at all", page.Body)
	}
	year, week := taken.ISOWeek()
	for _, d := range days {
		day, err := time.Parse(time.DateOnly, d[1])
		if y, w := day.ISOWeek(); err != nil || y == year && w == week {
			t.Fatal("offers a day in a full week", d[1], err)
		}
	}
	f := publicFormP2(t, page.Body, "/p/intake/api/public/book")
	f.set(t, "starts_at", k.moduleString(`SELECT to_char(starts_at+interval '3 hours','YYYY-MM-DD"T"HH24:MI:SS"Z"') FROM bookings WHERE lead_id=$1`, lead))
	if r := next.postNoCookies(f); r.Code != http.StatusConflict {
		t.Fatal("booked into a full week", r.Code, r.Body)
	}
}

// A link on the firm's website opens help that isn't on the booking page, and the page is
// then about that alone: no price, no hurry, nothing else to choose.
func TestCaseOnlyLink(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.coreFees(true, 16300, 42700)
	k.reviewArea()
	k.Admin.Must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Contracts", "stages": []string{"Intake"}})
	k.want(k.do(coretest.Admin, "POST", "/api/client-areas", "", map[string]any{"practice_area_id": k.PracticeArea, "title": "Sample Cases", "hidden": true}), 200)
	plain := k.want(k.public("plain").browser("GET", "/p/intake/start", nil), 200).Body
	if strings.Contains(plain, "Sample Cases") {
		t.Fatal("the hidden help is on the booking page")
	}
	page := k.want(k.public("linked").browser("GET", "/p/intake/start?pa=sample-cases", nil), 200).Body
	if strings.Count(page, `name="practice_area_id"`) != 1 || !strings.Contains(page, "data-read-first checked") || !strings.Contains(page, "about your case") || strings.Contains(page, "collected before we set") || !strings.Contains(page, `class="box urgent" hidden`) {
		t.Fatal("the link's page", page)
	}
}

// Staff decline with the firm's words, which point to the firm's page of other places to turn.
func TestCaseReviewDeclinedByEmail(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.setSetting("public_rate_per_minute", "200")
	form := k.reviewArea()
	if r := k.public("early").browser("GET", "/p/intake/help?pa="+k.PracticeArea, nil); r.Code != http.StatusNotFound {
		t.Fatal("a page nobody wrote", r.Code, r.Body)
	}
	_, first, _ := sendCase(k, "Jordan", k.email("declinedmail"))
	waiting := k.want(k.do(coretest.Staff, "GET", "/review?lead="+first, "", nil), 200)
	if !strings.Contains(waiting.Body, `name="email" value="true" checked`) || !strings.Contains(waiting.Body, "Read the email") || strings.Contains(waiting.Body, "{help}") || strings.Contains(waiting.Body, "other places to turn:") {
		t.Fatal("staff can't read what the email will say", waiting.Body)
	}
	set := map[string]any{"practice_area_id": k.PracticeArea, "form_id": form, "intro": "Sample words above the form.", "received": "Sample words after.", "decline_subject": "Sample subject", "decline": "Sample words for no.\n\nSample help:\n{help}", "help_title": "Sample help page", "help_body": "First sample place.\n\nSecond sample <place>."}
	k.want(k.do(coretest.Admin, "POST", "/api/review-areas", "", set), 200)
	help := "/p/intake/help?pa=" + k.PracticeArea
	page := k.want(k.public("helped").browser("GET", help, nil), 200)
	if !strings.Contains(page.Body, "<h1>Sample help page</h1>") || !strings.Contains(page.Body, "<p>First sample place.</p><p>Second sample &lt;place&gt;.</p>") {
		t.Fatal(page.Body)
	}
	if setup := k.want(k.do(coretest.Admin, "GET", "/forms", "", nil), 200); !strings.Contains(setup.Body, `value="Sample help page"`) || !strings.Contains(setup.Body, `href="`+help+`"`) {
		t.Fatal("the forms page doesn't show the help page")
	}
	sent := len(k.Mail.Messages())
	done := k.want(k.do(coretest.Staff, "POST", "/api/case-reviews/"+first+"/decline", "", map[string]any{"email": true}), 200)
	mail := k.Mail.Messages()
	if !strings.Contains(k.Admin.Must(http.StatusOK, "GET", "/api/v1/openapi.json", nil).Body, "can answer the same address") {
		// A core from before staff could write to a visitor: the words are there to copy.
		if !strings.Contains(done.Body, `"sent":false`) || len(mail) != sent {
			t.Fatal("says an email went that didn't", done.Body)
		}
		page = k.want(k.do(coretest.Staff, "GET", "/review?lead="+first, "", nil), 200)
		if !strings.Contains(page.Body, "Copy these words") || !strings.Contains(page.Body, "Email them these words") {
			t.Fatal(page.Body)
		}
		return
	}
	if !strings.Contains(done.Body, `"sent":true`) || len(mail) != sent+1 {
		t.Fatal("the email didn't go", done.Body, len(mail)-sent)
	}
	got := mail[sent].Data
	if !strings.Contains(got, "Subject: Sample subject") || !strings.Contains(got, "Sample words for no.") || !strings.Contains(got, help) {
		t.Fatal(got)
	}
	page = k.want(k.do(coretest.Staff, "GET", "/review?lead="+first, "", nil), 200)
	if !strings.Contains(page.Body, "your words for declining were emailed") || strings.Contains(page.Body, "Email them these words") {
		t.Fatal(page.Body)
	}
	// Once is enough, and a case declined without an email can still get one.
	if r := k.do(coretest.Staff, "POST", "/api/case-reviews/"+first+"/decline", "", map[string]any{"email": true}); r.Code != http.StatusConflict || len(k.Mail.Messages()) != sent+1 {
		t.Fatal("emailed twice", r.Code, r.Body)
	}
	_, second, _ := sendCase(k, "Morgan", k.email("declinedlater"))
	k.want(k.do(coretest.Staff, "POST", "/api/case-reviews/"+second+"/decline", "", map[string]any{}), 200)
	sent = len(k.Mail.Messages())
	k.want(k.do(coretest.Staff, "POST", "/api/case-reviews/"+second+"/decline", "", map[string]any{"email": true}), 200)
	if len(k.Mail.Messages()) != sent+1 {
		t.Fatal("the later email didn't go")
	}
}

// Declining sends nothing unless staff ask, and deletes the sealed answers.
func TestCaseReviewDeclined(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.coreFees(true, 16300, 42700)
	k.setSetting("public_rate_per_minute", "200")
	form := k.reviewArea()
	_, lead, _ := sendCase(k, "Jordan", k.email("declined"))
	sent, matters := len(k.Mail.Messages()), k.matters()
	k.want(k.do(coretest.Staff, "POST", "/api/case-reviews/"+lead+"/decline", "", map[string]any{"note": "Outside what we do"}), 200)
	raw := k.moduleString(`SELECT answers_json FROM case_reviews WHERE lead_id=$1`, lead)
	if strings.Contains(raw, `"number"`) || !strings.Contains(raw, "A sample decision") || len(k.Mail.Messages()) != sent || k.matters() != matters {
		t.Fatal("declining", raw)
	}
	page := k.want(k.do(coretest.Staff, "GET", "/review?lead="+lead, "", nil), 200)
	if !strings.Contains(page.Body, "Outside what we do") || !strings.Contains(page.Body, "aren&#39;t able to take it on") {
		t.Fatal(page.Body)
	}
	if r := k.do(coretest.Staff, "POST", "/api/case-reviews/"+lead+"/accept", "", map[string]any{}); r.Code != http.StatusConflict {
		t.Fatal("a declined case was accepted", r.Code, r.Body)
	}
	// An admin sees both halves in the preview, and nothing is kept.
	before := previewCounts(k)
	p := k.public("preview-browser")
	page = k.want(p.browser("GET", k.str(k.want(k.do(coretest.Admin, "POST", "/api/public-preview", "", map[string]any{}), 200), "url"), nil), 200)
	f := publicFormP2(t, page.Body, "/p/intake/api/public/lead")
	for name, value := range map[string]string{"first_name": "Avery", "last_name": "Sample", "email": k.email("previewcase"), "phone": k.phone(), "practice_area_id": k.PracticeArea, "situation": "A sample question.", "track": "something_else", "consent": "true"} {
		f.set(t, name, value)
	}
	page = k.want(p.postNoCookies(f), 200)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/case")
	f.set(t, "detail", "A sample decision")
	page = k.want(p.postNoCookies(f), 200)
	next := regexp.MustCompile(`href="(/p/intake/booking\?[^"]+)"`).FindStringSubmatch(page.Body)
	if next == nil {
		t.Fatal("the preview stops at the case", page.Body)
	}
	page = k.want(p.browser("GET", strings.ReplaceAll(next[1], "&amp;", "&"), nil), 200)
	page = k.want(p.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/book")), 200)
	if !strings.Contains(page.Body, "/p/intake/api/public/questionnaire") {
		t.Fatal("the preview asked an accepted person to pay", page.Body)
	}
	for name, n := range previewCounts(k) {
		if before[name] != n {
			t.Errorf("the preview changed %s from %d to %d", name, before[name], n)
		}
	}
	// Turned off, the same kind of help goes straight to a time.
	k.want(k.do(coretest.Admin, "POST", "/api/review-areas", "", map[string]any{"practice_area_id": k.PracticeArea, "form_id": ""}), 200)
	if form == "" || strings.Contains(k.want(k.do(coretest.Admin, "GET", "/api/review-areas", "", nil), 200).Body, form) {
		t.Fatal("still reading first")
	}
}

// coreSays reports whether the core these tests run on has a field Intake can do without.
func (k *kit) coreSays(field string) bool {
	k.t.Helper()
	return strings.Contains(k.Admin.Must(http.StatusOK, "GET", "/api/v1/openapi.json", nil).Body, `"`+field+`"`)
}

// Staff read the case whose deadline is closest first, and the person hears that their case
// arrived but never what we worked out.
func TestCaseDeadlineOrderAndArrival(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	k.setSetting("public_rate_per_minute", "200")
	form := k.str(k.wantOne(k.do(coretest.Admin, "POST", "/api/forms", "", map[string]any{"title": "Sample deadline form", "definition": map[string]any{"tracks": []any{map[string]any{"id": "main", "title": "Main", "screens": []any{
		map[string]any{"id": "case", "title": "Your case", "fields": []any{
			map[string]any{"id": "decided_on", "type": "date", "label": "When was it decided?"},
			map[string]any{"id": "decided_by", "type": "select", "label": "Who decided?", "options": []any{map[string]any{"value": "office", "label": "Sample Office"}, map[string]any{"value": "panel", "label": "Sample Panel"}}},
			map[string]any{"id": "detail", "type": "text", "label": "What was decided?"}}},
	}}}}}), http.StatusOK, http.StatusCreated), "id")
	set := map[string]any{"practice_area_id": k.PracticeArea, "form_id": form, "arrival": "Sample words that it arrived.", "deadline_date": "detail", "deadline_kind": "decided_by", "deadline_rules": "Sample Office = 1 year\npanel = 120 days"}
	k.want(k.do(coretest.Admin, "POST", "/api/review-areas", "", set), http.StatusUnprocessableEntity)
	set["deadline_date"], set["deadline_rules"] = "decided_on", "some time"
	k.want(k.do(coretest.Admin, "POST", "/api/review-areas", "", set), http.StatusUnprocessableEntity)
	set["deadline_rules"] = "Sample Office = 1 year\npanel = 120 days"
	k.want(k.do(coretest.Admin, "POST", "/api/review-areas", "", set), http.StatusOK)
	if page := k.want(k.do(coretest.Admin, "GET", "/forms", "", nil), 200); !strings.Contains(page.Body, `<option value="decided_on" selected>`) || !strings.Contains(page.Body, "Sample words that it arrived.") {
		t.Fatal("the forms page doesn't show what was set")
	}
	send := func(first, by string, daysAgo int) string {
		t.Helper()
		p := k.public("deadline-browser")
		f := publicFormP2(t, k.want(p.browser("GET", "/p/intake/start", nil), 200).Body, "/p/intake/api/public/lead")
		email := k.email("deadline")
		for name, value := range map[string]string{"first_name": first, "last_name": "Sample", "email": email, "phone": k.phone(), "practice_area_id": k.PracticeArea, "situation": "A sample question.", "track": "something_else", "consent": "true"} {
			f.set(t, name, value)
		}
		f = publicFormP2(t, k.want(p.postNoCookies(f), 200).Body, "/p/intake/api/public/case")
		if by != "" {
			f.set(t, "decided_on", time.Now().AddDate(0, 0, -daysAgo).Format(time.DateOnly))
			f.set(t, "decided_by", by)
		}
		before := len(k.Mail.Messages())
		page := k.want(p.postNoCookies(f), 200)
		if strings.Contains(strings.ToLower(page.Body), "estimated") {
			t.Fatal("the person reads our estimate", page.Body)
		}
		mail := k.Mail.Messages()[before:]
		if !k.coreSays("to_visitor") {
			if len(mail) != 0 {
				t.Fatal("unexpected email", len(mail))
			}
		} else if len(mail) != 1 || !strings.Contains(mail[0].Data, "Sample words that it arrived.") || !strings.Contains(mail[0].Data, email) || strings.Contains(mail[0].Data, "A sample question") {
			t.Fatal("the email that it arrived", mail)
		}
		return f.values.Get("lead_id")
	}
	plenty := send("Avery", "office", 10)
	unknown := send("Blake", "", 0)
	critical := send("Casey", "panel", 110)
	soon := send("Drew", "panel", 60)
	passed := send("Ellis", "office", 400)
	page := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), 200)
	at := -1
	for i, lead := range []string{passed, critical, unknown, soon, plenty} {
		place := strings.Index(page.Body, `data-review="`+lead+`"`)
		if place <= at {
			t.Fatal("out of order at", i, page.Body)
		}
		at = place
	}
	if r := k.want(k.do(coretest.Staff, "GET", "/review?lead="+critical, "", nil), 200); !strings.Contains(r.Body, "Critical") || !strings.Contains(r.Body, "Worked out from their answers") {
		t.Fatal("the case doesn't show its deadline", r.Body)
	}
}
