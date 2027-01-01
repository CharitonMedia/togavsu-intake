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

type onlineTimes struct {
	Slots []slot `json:"slots"`
	Ask   bool   `json:"ask_for_today"`
}

func (p *pub) times(emergency string) onlineTimes {
	p.k.t.Helper()
	var out onlineTimes
	p.k.decode(p.k.want(p.do("GET", "/p/intake/api/public/slots?emergency="+emergency+"&step_token="+url.QueryEscape(p.tok), nil), http.StatusOK), &out)
	return out
}

func datesOf(slots []slot) map[string]int {
	out := map[string]int{}
	for _, sl := range slots {
		out[sl.Date]++
	}
	return out
}

var todayLink = regexp.MustCompile(`https://[^/\s]+(/p/intake/today\?code=\S+)`)

// Nobody books today online until the firm approves it, emergencies included. The firm
// hears about a request at once, and an approval opens today to that one person.
func TestSameDayNeedsApproval(t *testing.T) {
	// Monday, 10 AM in Chicago.
	now := time.Date(2026, 3, 9, 15, 0, 0, 0, time.UTC)
	const monday = "2026-03-09"
	k := installedAt(t, now)
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	k.setSetting("public_rate_per_minute", "200")
	k.setSetting("emergency_notice_hours", "4")

	// A time today taken before the rule was on is refused again at payment, uncharged.
	early := k.public("EarlyBrowser/2026")
	early.start()
	first := k.str(k.want(early.lead(k.email("early"), k.phone(), "Casey", "Sample"), 201), "lead_id")
	today := early.times("true").Slots[0]
	if today.Date != monday {
		t.Fatal("no time today to begin with", today)
	}
	booked := k.want(early.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": early.tok, "lead_id": first, "starts_at": today.Start, "format": "in_person", "emergency": true}), 200)
	if pay := k.str(booked, "pay_url"); !strings.Contains(pay, "/p/intake/payment?") || !strings.Contains(pay, first) {
		t.Fatal("no page to pay on", pay)
	}
	early.tok = k.str(booked, "step_token")
	k.setSetting("same_day_approval", "true")
	r := early.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": early.tok, "lead_id": first, "method": "card", "payment_token": "tok-early", "amount_cents": 42700})
	if r.Code != http.StatusConflict || k.code(r) != "same_day_approval" || len(k.LawPay.Charges()) != 0 {
		t.Fatal("paying for today without approval", r.Code, r.Body, len(k.LawPay.Charges()))
	}

	p := k.public("TodayBrowser/2026")
	p.start()
	email := k.email("today")
	lead := k.str(k.want(p.lead(email, k.phone(), "Avery", "Sample"), 201), "lead_id")
	urgent, standard := p.times("true"), p.times("false")
	if datesOf(urgent.Slots)[monday] != 0 || datesOf(urgent.Slots)["2026-03-10"] == 0 || !urgent.Ask {
		t.Fatal("emergency times", datesOf(urgent.Slots), urgent.Ask)
	}
	if standard.Ask || datesOf(standard.Slots)[monday] != 0 {
		t.Fatal("a standard visit asks about today", standard.Ask)
	}
	// Staff on the phone are the approval.
	if datesOf(k.slots(true))[monday] == 0 {
		t.Fatal("staff can't book today")
	}
	if r = p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "starts_at": today.Start, "format": "in_person", "emergency": true}); r.Code != http.StatusConflict || k.code(r) != "same_day_approval" {
		t.Fatal("booked today without approval", r.Code, r.Body)
	}

	matters, notices := k.matters(), k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE 'Avery Sample is asking to meet today%'`)
	ask := map[string]any{"step_token": p.tok, "lead_id": lead}
	if asked := k.want(p.do("POST", "/p/intake/api/public/same-day", ask), 200); !strings.Contains(asked.Body, "We have your request to meet today") {
		t.Fatal(asked.Body)
	}
	k.want(p.do("POST", "/p/intake/api/public/same-day", ask), 200)
	if k.matters() != matters || k.events() != 0 || k.Count(`SELECT count(*) FROM core.notifications WHERE title LIKE 'Avery Sample is asking to meet today%'`) == notices {
		t.Fatal("asking opened a matter or an event, or told no one", k.matters()-matters, k.events())
	}
	home := k.want(k.do(coretest.Staff, "GET", "/home", "", nil), 200).Body
	if strings.Count(home, `data-today="`+lead+`"`) != 1 || !strings.Contains(home, "Approve and send the link") {
		t.Fatal("the request isn't on Intake home")
	}
	if r = k.do(coretest.ClientRole, "POST", "/api/same-day-requests/"+lead+"/approve", k.Open, map[string]any{}); r.Code < 400 {
		t.Fatal("a client approved a visit", r.Code)
	}

	sent := len(k.Mail.Messages())
	done := k.want(k.do(coretest.Staff, "POST", "/api/same-day-requests/"+lead+"/approve", "", map[string]any{}), 200)
	mail := k.Mail.Messages()
	if !strings.Contains(done.Body, `"sent":true`) || k.matters() != matters+1 || len(mail) != sent+2 {
		t.Fatal("approving", done.Body, k.matters()-matters, len(mail)-sent)
	}
	link := todayLink.FindStringSubmatch(mail[len(mail)-1].Data)
	if link == nil {
		t.Fatal("no link in the email", mail[len(mail)-1].Data)
	}
	// Approval is for this person. Anyone else still can't see today.
	if datesOf(early.times("true").Slots)[monday] != 0 {
		t.Fatal("one approval opened today to everyone")
	}
	visitor := k.public("link-browser")
	page := k.want(visitor.browser("GET", link[1]+"x", nil), 200)
	if r = visitor.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/today")); r.Code != 404 || !strings.Contains(r.Body, "We can see you today") {
		t.Fatal("a made-up code opened today", r.Code, r.Body)
	}
	page = k.want(visitor.browser("GET", link[1], nil), 200)
	page = k.want(visitor.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/today")), 200)
	if strings.Contains(page.Body, "Ask for today") || !strings.Contains(page.Body, "Mar 9") {
		t.Fatal("today isn't offered to the person approved", page.Body)
	}
	f := publicFormP2(t, page.Body, "/p/intake/api/public/book")
	page = k.want(visitor.postNoCookies(f), 200)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/pay")
	if f.values.Get("amount_cents") != "42700" {
		t.Fatal("the emergency fee isn't asked", f.values)
	}
	f.set(t, "payment_token", "tok-today")
	page = k.want(visitor.postNoCookies(f), 200)
	if !strings.Contains(page.Body, "/p/intake/api/public/questionnaire") {
		t.Fatal("paying", page.Body)
	}
	if k.matters() != matters+1 || len(k.LawPay.Charges()) != 1 || k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1 AND (starts_at AT TIME ZONE 'America/Chicago')::date='2026-03-09'`, lead) != 1 {
		t.Fatal("the booking", k.matters()-matters, len(k.LawPay.Charges()))
	}
	if strings.Contains(k.want(k.do(coretest.Staff, "GET", "/home", "", nil), 200).Body, `data-today="`+lead+`"`) {
		t.Fatal("still waiting after booking")
	}
	if r = k.do(coretest.Staff, "POST", "/api/same-day-requests/"+lead+"/approve", "", map[string]any{}); r.Code != http.StatusConflict {
		t.Fatal("a new link for someone who booked", r.Code, r.Body)
	}
}

// Without scripts the same request is a form on the booking page, and a declined visitor
// still books another day.
func TestSameDayDeclined(t *testing.T) {
	now := time.Date(2026, 3, 9, 15, 0, 0, 0, time.UTC)
	k := installedAt(t, now)
	k.firm()
	k.enablePublic()
	k.coreFees(false, 16300, 42700)
	k.setSetting("public_rate_per_minute", "200")
	k.setSetting("same_day_approval", "true")
	p := k.public("plain-browser")
	page := k.want(p.browser("GET", "/p/intake/start", nil), 200)
	if !strings.Contains(page.Body, `id="visit-today" hidden`) {
		t.Fatal("the first page has no place to ask for today")
	}
	f := publicFormP2(t, page.Body, "/p/intake/api/public/lead")
	for name, value := range map[string]string{"first_name": "Jordan", "last_name": "Sample", "email": k.email("declinedtoday"), "phone": k.phone(), "practice_area_id": k.PracticeArea, "consent": "true", "emergency": "true"} {
		f.set(t, name, value)
	}
	page = k.want(p.postNoCookies(f), 200)
	f = publicFormP2(t, page.Body, "/p/intake/api/public/same-day")
	lead := f.values.Get("lead_id")
	page = k.want(p.postNoCookies(f), 200)
	if !strings.Contains(page.Body, "We have your request to meet today") || strings.Contains(page.Body, "Ask for today") {
		t.Fatal("asking", page.Body)
	}
	sent, matters := len(k.Mail.Messages()), k.matters()
	if said := k.want(k.do(coretest.Staff, "POST", "/api/same-day-requests/"+lead+"/decline", "", map[string]any{}), 200); !strings.Contains(said.Body, "Jordan Sample") {
		t.Fatal(said.Body)
	}
	if len(k.Mail.Messages()) != sent || k.matters() != matters {
		t.Fatal("declining sent something or opened a matter")
	}
	if r := p.postNoCookies(f); r.Code != http.StatusConflict || !strings.Contains(r.Body, "fit a visit in today") {
		t.Fatal("asked again after the answer", r.Code, r.Body)
	}
	if r := k.do(coretest.Staff, "POST", "/api/same-day-requests/"+lead+"/approve", "", map[string]any{}); r.Code != http.StatusConflict {
		t.Fatal("approved after declining", r.Code)
	}
	page = k.want(p.postNoCookies(publicFormP2(t, page.Body, "/p/intake/api/public/book")), 200)
	if k.moduleCount(`SELECT count(*) FROM bookings WHERE lead_id=$1 AND (starts_at AT TIME ZONE 'America/Chicago')::date>'2026-03-09'`, lead) != 1 {
		t.Fatal("another day wasn't booked", page.Body)
	}
}

// A firm can let people leave the kind of help open, and names where those visits go.
func TestHelpLeftOpen(t *testing.T) {
	k := installed(t)
	k.firm()
	k.enablePublic()
	p := k.public("open-browser")
	p.start()
	body := map[string]any{"step_token": p.tok, "first_name": "Riley", "last_name": "Sample", "email": k.email("open"), "phone": k.phone(), "consent": true}
	if r := p.do("POST", "/p/intake/api/public/lead", body); r.Code != 422 || !strings.Contains(r.Body, "choose what you") {
		t.Fatal("no kind of help", r.Code, r.Body)
	}
	var areas struct {
		Data []struct {
			ID   string `json:"practice_area_id"`
			Name string `json:"practice_area"`
		} `json:"data"`
	}
	k.decode(k.want(k.do(coretest.Admin, "GET", "/api/client-areas", "", nil), 200), &areas)
	for _, a := range areas.Data {
		if a.ID == k.PracticeArea {
			k.setSetting("area_when_unsure", strings.ToLower(a.Name))
		}
	}
	page := p.start().Body
	if regexp.MustCompile(`name="practice_area_id"[^>]* required`).MatchString(page) {
		t.Fatal("the page still asks everyone to choose")
	}
	body["step_token"] = p.tok
	lead := k.str(k.want(p.do("POST", "/p/intake/api/public/lead", body), 201), "lead_id")
	if got := k.moduleString(`SELECT practice_area_id FROM leads WHERE id=$1`, lead); got != k.PracticeArea {
		t.Fatal(got)
	}
}
